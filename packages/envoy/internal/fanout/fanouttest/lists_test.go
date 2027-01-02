package fanouttest

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAMessageIsOwedToWhomTheRouterSendsIt(t *testing.T) {
	topics := [][]string{
		{"notifications.dispatch.issue.DEMO.>"},
		{"notifications.dispatch.issue.DEMO.DEMO-1.>"},
		{"notifications.dispatch.issue.DEMO-1.>"},
		{"notifications.dispatch.issue.DEMO.DEMO-1.comment.created"},
		{"notifications.dispatch.issue.DEMO.DEMO-1.comment.created.>"},
		{"notifications.dispatch.issue.DEMO.*.comment.created"},
		{"notifications.github.example-owner.example-repo.pr.1.>"},
		{"notifications.slack.*.C0C.message", "notifications.slack.T09.>"},
		{"notifications.agent.>"},
		{"notifications.agent.s0", "notifications.agent.*"},
		{"notifications.>"},
		{},
		{"notifications.github.example-owner.example-repo.>"},
		{"notifications.github.example-owner.example-repo.ci.>"},
		{"notifications.github.*.*.body"},
	}
	var sessions []string
	standing := map[string]*ReplayList{}
	st := route.New(FixtureLists{}, FixtureVisibility{})
	var entries []route.ListEntry
	for i, of := range topics {
		session := fmt.Sprintf("s%d", i)
		sessions = append(sessions, session)
		standing[session] = &ReplayList{Session: session, Kind: ListKind, Topics: of}
		entries = append(entries, route.ListEntry{Session: session, Kind: route.EntryList, Topics: of, Rights: FixtureRights(FixtureContext(session)), Change: 1, Seq: uint64(i + 1)})
	}
	st.Load(entries)
	pad := bytes.Repeat([]byte{'x'}, 2048)
	follow, reached := followersOf(sessions, standing), map[string]bool{}
	for i, subject := range []string{
		"notifications.dispatch.issue.DEMO.DEMO-1.comment.created",
		"notifications.dispatch.issue.DEMO-1.comment.created",
		"notifications.dispatch.issue.DEMO.DEMO-2.comment.created",
		"notifications.dispatch.issue.DEMO.DEMO-1",
		"notifications.dispatch.issue.DEMO",
		"notifications.github.example-owner.example-repo.pr.1.comment",
		"notifications.github.example-owner.example-repo.pr.1",
		"notifications.github.example-owner.example-repo.ci.main",
		"notifications.github.example-owner.example-repo.body",
		"notifications.slack.T09.C0C.message",
		"notifications.slack.T09.C0D.message",
		"notifications.agent.s11",
		"notifications.agent.DEMO.s11",
		"notifications.agent.s0",
		"notifications.agent.nobody",
	} {
		m, _, err := dayMessage(ReplayMessage{Seq: uint64(100 + i), Time: stageDay, Subject: subject, Source: "agent", DataBytes: 900}, fmt.Sprintf("pace-%d", i), 0, false, pad)
		if err != nil {
			t.Fatal(err)
		}
		verdict, err := st.Apply(route.Message{LogID: strings.Repeat("a", 32), Seq: uint64(100 + i), StoredAt: stageDay.UnixNano(), Subject: subject, First: subject, Header: m.Header, Data: m.Data})
		if err != nil || len(verdict.Dropped) != 0 {
			t.Fatalf("%s: the router drops %+v, %v", subject, verdict.Dropped, err)
		}
		var sent, owed, followed []string
		for _, c := range verdict.Copies {
			sent = append(sent, c.Session)
			reached[c.Session] = true
		}
		for _, session := range sessions {
			if standing[session].owes(subject) {
				owed = append(owed, session)
			}
		}
		for _, to := range follow.of(subject) {
			followed = append(followed, sessions[to])
		}
		slices.Sort(sent)
		slices.Sort(owed)
		slices.Sort(followed)
		if !slices.Equal(owed, sent) || !slices.Equal(followed, sent) {
			t.Errorf("%s is owed to %q by each list and to %q by all of them; the router sends it to %q", subject, owed, followed, sent)
		}
	}
	for _, session := range []string{"s0", "s1", "s2", "s3", "s5", "s6", "s7", "s10", "s11", "s12", "s13", "s14"} {
		if !reached[session] {
			t.Errorf("no message of the table reaches %s, so it compares nothing", session)
		}
	}
}

func TestAnEntryStandsForAnEarlierChangeThatItShows(t *testing.T) {
	first, demo, other := issueTopic+"FIRST.>", issueTopic+"DEMO.>", issueTopic+"OTHER.>"
	w, err := ReadWindow(replayOf(t, []string{"a"},
		listAt(0, "a", ListKind, first), messageAt(1, time.Minute, issueTopic+"DEMO.DEMO-1.comment.created"),
		listAt(2*time.Minute, "a", ListKind, first, demo), listAt(3*time.Minute, "a", ListKind, first, demo, other), listAt(4*time.Minute, "a", ListKind, first, demo),
		listAt(5*time.Minute, "a", ListKind, first, demo, other),
	), Arrangement{Name: "test", From: time.Second, Span: time.Hour, Sets: 1})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	wrote := func(minutes float64, topics ...string) route.ListEntry {
		at := began.Add(time.Duration(minutes*float64(time.Minute)) - time.Second)
		return route.ListEntry{Session: "a", Kind: route.EntryList, Seq: uint64(10 * minutes), StoredAt: at.UnixNano(), Topics: topics}
	}
	for _, c := range []struct {
		name    string
		entries []route.ListEntry
		stood   []uint64
		absent  int
	}{
		{"each written", []route.ListEntry{wrote(2, first, demo), wrote(3, first, demo, other), wrote(4, first, demo), wrote(5, first, demo, other)}, []uint64{20, 30, 40, 50}, 0},
		{"each written, by a clock half a second behind", []route.ListEntry{wrote(1.992, first, demo), wrote(2.992, first, demo, other), wrote(3.992, first, demo), wrote(4.992, first, demo, other)}, []uint64{19, 29, 39, 49}, 0},
		{"the first two written at once", []route.ListEntry{wrote(3, first, demo, other), wrote(4, first, demo), wrote(5, first, demo, other)}, []uint64{30, 30, 40, 50}, 0},
		{"one topic never written", []route.ListEntry{wrote(3, first, other), wrote(4, first), wrote(5, first, other)}, []uint64{0, 30, 40, 50}, 1},
		{"the second never written", []route.ListEntry{wrote(2, first, demo), wrote(4, first, demo), wrote(5, first, demo, other)}, []uint64{20, 0, 40, 50}, 1},
		{"the second and the third never written", []route.ListEntry{wrote(2, first, demo), wrote(5, first, demo, other)}, []uint64{20, 0, 0, 50}, 2},
		{"the first alone written", []route.ListEntry{wrote(2, first, demo)}, []uint64{20, 0, 0, 0}, 3},
		{"none written, beside an older entry like the first", []route.ListEntry{wrote(1, first, demo)}, []uint64{0, 0, 0, 0}, 4},
	} {
		if seqs, absent, err := w.stood(began, map[string][]route.ListEntry{"a": c.entries}); err != nil || !slices.Equal(seqs, c.stood) || absent != c.absent {
			t.Errorf("%s: the changes stand at %v, %d of them nowhere, %v; want %v and %d", c.name, seqs, absent, err, c.stood, c.absent)
		}
	}
}

// TestAListCountsFromItsPlaceInTheLog plays six messages a second apart in two sets, at 110, 111, 120 and so on, to a
// session that takes a topic on between the second and the third, and off between the fourth and the fifth.
func TestAListCountsFromItsPlaceInTheLog(t *testing.T) {
	const on, off, subject = 2500 * time.Millisecond, 4500 * time.Millisecond, issueTopic + "DEMO.DEMO-1.comment.created"
	first, demo, other := issueTopic+"FIRST.>", issueTopic+"DEMO.>", issueTopic+"OTHER.>"
	records := []ReplayRecord{listAt(0, "a", ListKind, first, "notifications.agent.a")}
	for i := range 6 {
		at := time.Duration(i+1) * time.Second
		switch i {
		case 2:
			records = append(records, listAt(on, "a", ListKind, first, demo, "notifications.agent.a"))
		case 4:
			records = append(records, listAt(off, "a", ListKind, first, other, "notifications.agent.a", "notifications.agent.b"))
		}
		var to []int32
		if i == 2 || i == 3 {
			to = []int32{0}
		}
		records = append(records, messageAt(uint64(i+1), at, subject, to...))
	}
	w, err := ReadWindow(replayOf(t, []string{"a"}, records...), Arrangement{Name: "test", From: 500 * time.Millisecond, Span: time.Minute, Sets: 2, Paced: true, NoConditions: true})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(seq uint64) time.Time { return began.Add(time.Duration(seq-105) * 100 * time.Millisecond) }
	wrote := func(seq uint64, set int, projects ...string) route.ListEntry {
		e := route.ListEntry{Session: SetName("a", set, 2), Kind: route.EntryList, Seq: seq, StoredAt: at(seq).UnixNano()}
		for _, project := range projects {
			e.Topics = append(e.Topics, fmt.Sprintf("%s%sS%d.>", issueTopic, project, set))
		}
		return e
	}
	inTime := []route.ListEntry{wrote(129, 1, "FIRST", "DEMO"), wrote(145, 1, "FIRST", "OTHER")}
	for _, c := range []struct {
		name   string
		late   []route.ListEntry
		stood  []uint64
		stored []uint64
		lists  ListsStood
		missed []string
		named  string
	}{
		{"both late", []route.ListEntry{wrote(108, 0, "FIRST"), wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{140, 150},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, nil, ""},
		{"both late, and the copy between them lost", []route.ListEntry{wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{150},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, []string{"1 of 4 copies were not stored"}, "has no copy of 140"},
		{"both late, and the last copy before the second lost", []route.ListEntry{wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{140},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, []string{"1 of 4 copies were not stored"}, "has no copy of 150"},
		{"both late, and a copy from before the first", []route.ListEntry{wrote(135, 0, "FIRST", "DEMO"), wrote(155, 0, "FIRST", "OTHER")}, []uint64{135, 129, 155, 145}, []uint64{130, 140, 150},
			ListsStood{Changes: 4, LatestSeconds: 1, Gained: 1, Dropped: 1}, []string{"1 of 5 stored copies are owed to nobody"}, "of 130 at"},
		{"the first never written", []route.ListEntry{wrote(155, 0, "FIRST", "OTHER")}, []uint64{0, 129, 155, 145}, nil,
			ListsStood{Changes: 4, Absent: 1, LatestSeconds: 1, Gained: 1}, []string{"3 of 5 copies were not stored"}, "has no copy of 130"},
		{"never written", nil, []uint64{0, 129, 0, 145}, []uint64{140},
			ListsStood{Changes: 4, Absent: 2, LatestSeconds: 0.4}, []string{"1 of 4 copies were not stored"}, "has no copy of 130"},
	} {
		t.Run(c.name, func(t *testing.T) {
			seqs, absent, err := w.stood(began, map[string][]route.ListEntry{"a-0": c.late, "a-1": inTime})
			if err != nil || !slices.Equal(seqs, c.stood) || int64(absent) != c.lists.Absent {
				t.Fatalf("the lists stand at %v, %d of them nowhere, %v; want %v", seqs, absent, err, c.stood)
			}
			l := &Loaded{Shared: true, ListSeqs: seqs, FirstSeq: 110, LastSeq: 161, Messages: 6, Began: began, Ended: at(161), Whole: true}
			run := ReplicaRun{Started: began, TimesFrom: l.FirstSeq}
			for seq := l.FirstSeq; seq <= l.LastSeq; seq++ {
				run.LogTimes = append(run.LogTimes, at(seq).Sub(began).Nanoseconds())
			}
			var stored []StoredCopy
			for set, of := range [][]uint64{c.stored, {131, 141}} {
				for _, seq := range of {
					session := SetName("a", set, 2)
					stored = append(stored, StoredCopy{Session: session, Context: FixtureContext(session), Seq: uint64(len(stored) + 1), Kind: native.SessionMailCopyKindMessage, LogSeq: seq, LogTime: at(seq).UnixNano(), StoredAt: at(seq).Add(time.Millisecond).UnixNano()})
				}
			}
			for i := range 6 {
				l.Seqs, l.Sent, l.Blocked = append(l.Seqs, uint64(110+10*i), uint64(111+10*i)), append(l.Sent, at(uint64(110+10*i)).Sub(began).Nanoseconds()), append(l.Blocked, 0)
			}
			judged, _ := Judge(w, l, run, stored, nil, Terms{})
			judged.Lists.LatestSeconds = math.Round(10*judged.Lists.LatestSeconds) / 10
			if judged.Lists != c.lists || !slices.Equal(judged.missed(), c.missed) {
				t.Errorf("the lists are %+v and missed is %q; want %+v and %q", judged.Lists, judged.missed(), c.lists, c.missed)
			}
			if c.named != "" && !slices.ContainsFunc(judged.Copies.Examples, func(example string) bool {
				return strings.HasPrefix(example, "a-0 ") && strings.Contains(example, c.named)
			}) {
				t.Errorf("the copies named are %q, want one of a-0 that %q", judged.Copies.Examples, c.named)
			}
		})
	}
}

func TestASessionIsOwedItsOwnMailThatWaitedForItsFirstList(t *testing.T) {
	const own, subagents, topic, came = "notifications.agent.comes", "notifications.agent.subagent~Y29tZXM~worker", issueTopic + "DEMO.DEMO-1.comment.created", 165
	began := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(seq uint64) time.Time { return began.Add(time.Duration(seq-105) * 100 * time.Millisecond) }
	entry := func(seq uint64, topics ...string) route.ListEntry {
		return route.ListEntry{Kind: route.EntryList, Seq: seq, StoredAt: at(seq).UnixNano(), Topics: topics}
	}
	withTopic := entry(came, issueTopic+"DEMO.>")
	for _, c := range []struct {
		name                   string
		comes, stays           []uint64
		subjects               map[uint64]string
		first                  route.ListEntry
		gap                    string
		wrongRights, noEntries bool
		missed                 []string
		explained              uint64
		gaps, waited           int64
		late                   bool
	}{
		{name: "each copy", comes: []uint64{110, 160, 170, 180}, waited: 3},
		{name: "one that waited is lost", comes: []uint64{160, 170, 180}, waited: 3, missed: []string{"1 of 8 copies were not stored"}},
		{name: "one that waited comes twice", comes: []uint64{110, 110, 160, 170, 180}, waited: 3, missed: []string{"1 of 8 copies were stored twice"}},
		{name: "one that waited comes out of order", comes: []uint64{160, 110, 170, 180}, waited: 3, missed: []string{"1 of 8 copies were stored out of order"}},
		{name: "one that waited for another session", comes: []uint64{110, 160, 170, 180}, stays: []uint64{110}, waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "one to its subagent, from before its list", comes: []uint64{110, 120, 160, 170, 180}, waited: 3, explained: 120},
		{name: "one on its topic, from before its list", comes: []uint64{110, 150, 160, 170, 180}, waited: 3, explained: 150},
		{name: "one on a topic that its first entry lacks", comes: []uint64{110, 150, 160, 170, 180}, first: entry(came), waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "one on its topic, from before its first direct mail", comes: []uint64{110, 120, 160, 170, 180}, subjects: map[uint64]string{110: topic, 120: own}, waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "one to its subagent, under other rights", comes: []uint64{110, 120, 160, 170, 180}, wrongRights: true, waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "one to its subagent twice", comes: []uint64{110, 120, 120, 160, 170, 180}, waited: 3, explained: 120, missed: []string{"1 of 8 copies were stored twice"}},
		{name: "one to its subagent out of order", comes: []uint64{110, 160, 120, 170, 180}, waited: 3, explained: 120, missed: []string{"1 of 8 copies were stored out of order"}},
		{name: "a gap for its subagents' mail", comes: []uint64{0, 110, 160, 170, 180}, gap: native.FanoutGapSubagentMailBeforeList, waited: 3, gaps: 1},
		{name: "a second gap for its subagents' mail", comes: []uint64{0, 0, 110, 160, 170, 180}, gap: native.FanoutGapSubagentMailBeforeList, waited: 3, gaps: 1, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "a gap for its subagents' mail, which has only some after its list", comes: []uint64{0, 110, 160, 170, 180}, subjects: map[uint64]string{120: "notifications.agent.elsewhere", 180: subagents}, gap: native.FanoutGapSubagentMailBeforeList, waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "another gap", comes: []uint64{0, 110, 160, 170, 180}, gap: native.FanoutGapRowLost, waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "a gap whose reason the record lacks", comes: []uint64{0, 110, 160, 170, 180}, waited: 3, missed: []string{"1 of 9 stored copies are owed to nobody"}},
		{name: "one from after a first entry that lacks the topic", comes: []uint64{110, 160, 170, 180}, first: entry(155), waited: 2, late: true},
		{name: "each copy, in a record without the lists' entries", comes: []uint64{110, 160, 170, 180}, noEntries: true, waited: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			message := func(seq uint64, subject string, to ...int32) ReplayRecord {
				return messageAt(seq, time.Duration(seq)*time.Second, cmp.Or(c.subjects[100+10*seq], subject), to...)
			}
			w := readWindow(t, replayOf(t, []string{"comes", "returns", "stays"},
				listAt(0, "returns", ListKind), listAt(0, "stays", ListKind, issueTopic+"DEMO.>"), listAt(100*time.Millisecond, "returns", OwnEndKind),
				message(1, own), message(2, subagents), message(3, "notifications.agent.returns", 1), message(4, topic, 2),
				listAt(4200*time.Millisecond, "comes", ListKind, issueTopic+"DEMO.>"), listAt(4200*time.Millisecond, "returns", ListKind),
				message(5, topic, 0, 2), message(6, own, 0), message(7, topic, 0, 2), message(8, own, 0),
			), Arrangement{Name: "test", From: 500 * time.Millisecond, Span: time.Minute, Sets: 1, Paced: true, NoConditions: true, JudgeQuiet: true, Bars: CopyBars})
			if c.first.Seq == 0 {
				c.first = withTopic
			}
			l := &Loaded{Shared: true, ListSeqs: []uint64{came, came + 1}, FirstSeq: 110, LastSeq: 180, Messages: 8, Began: began, Ended: at(180), Whole: true}
			if !c.noEntries {
				l.FirstLists = map[string]route.ListEntry{"comes": c.first, "returns": entry(came + 1)}
			}
			run := ReplicaRun{Started: began, TimesFrom: l.FirstSeq}
			for seq := l.FirstSeq; seq <= l.LastSeq; seq++ {
				if run.LogTimes = append(run.LogTimes, at(seq).Sub(began).Nanoseconds()); seq%10 == 0 {
					l.Seqs, l.Sent, l.Blocked = append(l.Seqs, seq), append(l.Sent, at(seq).Sub(began).Nanoseconds()), append(l.Blocked, 0)
				}
			}
			var stored []StoredCopy
			hosts := &Hosts{signIns: map[string][]signIn{}, got: map[string][]hosted{}, returns: map[string][]int64{}}
			for session, of := range map[string][]uint64{"comes": c.comes, "returns": {130}, "stays": append(c.stays, 140, 150, 170)} {
				in, from := began.Add(-time.Hour), uint64(0)
				if session != "stays" {
					in, from = at(came-10), came+20
				}
				hosts.signIns[session] = []signIn{{in.UnixNano(), FixtureContext(session)}}
				for _, seq := range of {
					s := StoredCopy{Session: session, Context: FixtureContext(session), Seq: uint64(len(stored) + 1), Kind: native.SessionMailCopyKindMessage, LogSeq: seq, StoredAt: at(max(seq, from)).Add(time.Duration(seq) * time.Millisecond).UnixNano()}
					if seq == 0 {
						s.Kind, s.Reason = native.SessionLiveGap, c.gap
					} else {
						s.LogTime = at(seq).UnixNano()
						hosts.got[session] = append(hosts.got[session], hosted{seq, s.StoredAt + 1e6})
					}
					if c.wrongRights && seq == 120 {
						s.Context = FixtureContext("another")
					}
					stored = append(stored, s)
				}
				slices.SortFunc(hosts.got[session], func(a, b hosted) int { return cmp.Compare(a.seq, b.seq) })
			}
			judged, _ := Judge(w, l, run, stored, nil, Terms{Hosts: hosts})
			if !c.late && !slices.Equal(judged.missed(), c.missed) {
				t.Errorf("missed is %q; want %q", judged.missed(), c.missed)
			}
			if c.late && (len(judged.Lost) != 0 || judged.HostTimes.Late != 1 || !slices.ContainsFunc(judged.Failures, func(failure string) bool {
				return strings.Contains(failure, "stored 1 of 3 judged copies more than 2s")
			})) {
				t.Errorf("missed is %q, and %d copies were late at their hosts; want one late copy of three, there and in its mailbox", judged.missed(), judged.HostTimes.Late)
			}
			judged.Lists.LatestSeconds = math.Round(10*judged.Lists.LatestSeconds) / 10
			if want := (ListsStood{Changes: 2, LatestSeconds: 2.4, Dropped: 1, Waited: c.waited}); judged.Lists != want || judged.EndedBefore.Messages != 0 {
				t.Errorf("the lists are %+v, and %d messages are left out; want %+v and none", judged.Lists, judged.EndedBefore.Messages, want)
			}
			copies, number := int64(0), "a gap"
			if c.explained != 0 {
				copies, number = 1, fmt.Sprintf("the copy of %d", c.explained)
			}
			if fault := judged.KnownFault; fault.Copies != copies || fault.Gaps != c.gaps || int64(len(fault.Examples)) != copies+c.gaps || slices.ContainsFunc(fault.Examples, func(example string) bool {
				return !strings.HasPrefix(example, "comes of slice ") || !strings.Contains(example, number)
			}) {
				t.Errorf("of the known fault are %+v; want %d copies and %d gaps, each of them named with %q of comes", fault, copies, c.gaps, number)
			}
			stopped, _ := Judge(w, l, run, stored, nil, Terms{Hosts: hosts, ByHand: at(230)})
			timed, upToStop := int64(0), int64(0)
			for i := range judged.Slices {
				timed, upToStop = timed+judged.Slices[i].Whole.Copies, upToStop+stopped.Slices[i].UpToStop.Copies
			}
			if want := 8 - c.waited; timed != want || judged.HostTimes.Copies != want || upToStop != want {
				t.Errorf("the times count %d copies, those at the hosts %d, and those up to a stop %d; want %d, which waited for no session", timed, judged.HostTimes.Copies, upToStop, want)
			}
			var waited WaitedTimes
			if judged.WaitedTimes != nil {
				waited = *judged.WaitedTimes
				for _, seconds := range []*float64{&waited.Median, &waited.P99, &waited.Most} {
					*seconds = math.Round(1000**seconds) / 1000
				}
			}
			switch {
			case c.noEntries && waited != WaitedTimes{Unknown: 3}:
				t.Errorf("the times of the mail that waited are %+v; want those of three copies unknown", waited)
			case c.name == "each copy" && waited != WaitedTimes{Copies: 3, Median: 2.11, P99: 2.16, Most: 2.16, Session: "comes", LogSeq: 160}:
				t.Errorf("the times of the mail that waited are %+v; want three from the first entry on, the longest 2.16 s for comes's 160", waited)
			}
		})
	}
	t.Run("a session that had its list all along", func(t *testing.T) {
		w := readWindow(t, replayOf(t, []string{"stays"}, listAt(0, "stays", ListKind), messageAt(1, time.Second, "notifications.agent.stays", 0), listAt(2*time.Second, "stays", ListKind, issueTopic+"DEMO.>")),
			Arrangement{Name: "test", From: 500 * time.Millisecond, Span: time.Minute, Sets: 1, Paced: true, JudgeQuiet: true, Bars: CopyBars})
		l := &Loaded{Shared: true, ListSeqs: []uint64{came}, FirstLists: map[string]route.ListEntry{"stays": withTopic}, FirstSeq: 150, LastSeq: 150, Messages: 1, Seqs: []uint64{150}, Sent: []int64{0}, Blocked: []int64{0}, Began: began, Ended: began, Whole: true}
		stored := []StoredCopy{{Session: "stays", Context: FixtureContext("stays"), Seq: 1, Kind: native.SessionMailCopyKindMessage, LogSeq: 150, LogTime: began.UnixNano(), StoredAt: began.Add(6 * time.Second).UnixNano()}}
		judged, copies := Judge(w, l, ReplicaRun{Started: began, TimesFrom: 150, LogTimes: []int64{0}}, stored, nil, Terms{})
		if judged.Lists.Waited != 0 || len(copies) != 1 || copies[0].Waited || !slices.ContainsFunc(judged.Failures, func(failure string) bool {
			return strings.Contains(failure, "stored 1 of 1 judged copies more than 2s")
		}) {
			t.Errorf("its direct mail from before a change of its topics: the lists are %+v, the copies %+v, missed is %q; want one late copy, which did not wait", judged.Lists, copies, judged.missed())
		}
	})
}
