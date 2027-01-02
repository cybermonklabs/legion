package fanouttest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestSetSubjectNamesTheSetInTheTokenThatTellsWhoseMailItIs(t *testing.T) {
	session := func(token string) bool { return token == "01a2" }
	for subject, want := range map[string]string{
		"notifications.agent.01a2":                                       "notifications.agent.01a2-3",
		"notifications.agent.subagent~MDFhMg~child1":                     "notifications.agent.subagent~MDFhMi0z~child1",
		"notifications.github.example-owner.example-repo.pr.1.>":         "notifications.github.example-owner-3.example-repo.pr.1.>",
		"github.example-owner.other-repo.pr.7.>":                         "github.example-owner-3.other-repo.pr.7.>",
		"notifications.slack.*.C0EXAMPLE01.message":                      "notifications.slack.*.C0EXAMPLE01-3.message",
		"notifications.dispatch.issue.INFRA.INFRA-1.comment.>":           "notifications.dispatch.issue.INFRAS3.INFRAS3-1.comment.>",
		"notifications.dispatch.issue.DEMO-1.>":                          "notifications.dispatch.issue.DEMOS3-1.>",
		"notifications.dispatch.issue.INFRA.>":                           "notifications.dispatch.issue.INFRAS3.>",
		"notifications.legion.wake":                                      "notifications.legion.wake-3",
		"notifications.envoy.takeover.example-host.01a2.0123456789abcde": "notifications.envoy.takeover.example-host.01a2-3.0123456789abcde",
		"notifications.envoy.kept.cursor.example-role":                   "notifications.envoy.kept.cursor.example-role-3",
	} {
		if got, err := setSubject(subject, 3, 16, session); err != nil || got != want {
			t.Errorf("set 3 of %s: %s, %v; want %s", subject, got, err, want)
		}
		if got, err := setSubject(subject, 0, 1, session); err != nil || got != subject {
			t.Errorf("the only set of %s: %s, %v; want it unchanged", subject, got, err)
		}
	}
	if got, err := setSubject("notifications.github.*.legion.pr.1.>", 3, 16, session); err == nil {
		t.Errorf("a topic of every owner became %s, which other sets' messages match too; want an error", got)
	}
}

func TestTheNamesOfASetsSessionsAndSoTheirSlicesStayFixed(t *testing.T) {
	const session = "01a20000-0000-7000-8000-000000000001"
	if got := SetName(session, 0, 1); got != session {
		t.Errorf("the only set's session is %s, want the day's own name", got)
	}
	for set, want := range map[int]string{0: session + "-0", 9: session + "-9", 15: session + "-15"} {
		if got := SetName(session, set, 16); got != want {
			t.Errorf("set %d of 16 is %s, want %s", set, got, want)
		}
	}
	sets := map[string]int{}
	for _, a := range Arrangements {
		sets[a.Name] = a.Sets
	}
	if want := map[string]int{"smoke": 1, "busiest-15m": 10, "busiest-15m-one-set": 1, "busiest-1h": 10, "before-return-4h": 10, "busiest-2m": 16, "burst": 10, "burst-2306": 10, "one-session": 1, "one-session-fast": 1, "day": 1}; !maps.Equal(sets, want) {
		t.Errorf("the arrangements have the sets %v, want %v", sets, want)
	}
}

func TestTheWindowAsOneSetIsTheTenSetsWindowWithItsOwnBars(t *testing.T) {
	ten, err := ArrangementOf("busiest-15m")
	if err != nil {
		t.Fatal(err)
	}
	want := ten
	want.Name, want.Sets, want.ReadBar, want.JudgeQuiet, want.OldBlocks = "busiest-15m-one-set", 1, 0, true, true
	if one, err := ArrangementOf(want.Name); err != nil || one != want {
		t.Errorf("the window as one set is %+v, %v; want %+v", one, err, want)
	}
}

func TestTheBusiestHourIsHeldToItsTimesAndTheHoursBeforeTheReturnSayWhyTheyAreNot(t *testing.T) {
	for _, c := range []struct {
		name string
		span time.Duration
		bars Bars
		away bool
	}{{"busiest-1h", time.Hour, CopyBars, false}, {"before-return-4h", 4 * time.Hour, NoBars, true}} {
		a, err := ArrangementOf(c.name)
		if err != nil {
			t.Fatal(err)
		}
		if a.From != 20*time.Hour || a.Span != c.span || a.Sets != 10 || !a.Paced || a.Faults || !a.NoConditions || a.Bars != c.bars || (a.NoTimeBar != "") != c.away || a.Away != c.away || a.JudgeQuiet == c.away {
			t.Errorf("%s is %+v; want %s from 20:00 in ten sets at the day's pace, without the fault's events, with the bars %q, and with its sessions away, a reason for no time bar and its quiet copies not judged: %v", c.name, a, c.span, c.bars, c.away)
		}
	}
}

func TestSetSubjectKeepsBothFormsOfAnIssuesTopicTogether(t *testing.T) {
	never := func(string) bool { return false }
	const canonical = "notifications.dispatch.issue.DEMO.DEMO-1.comment.added"
	twin, ok := contracts.LegacyTwin(canonical)
	if !ok {
		t.Fatalf("%s has no older form", canonical)
	}
	of, err := setSubject(canonical, 7, 16, never)
	if err != nil {
		t.Fatal(err)
	}
	ofTwin, err := setSubject(twin, 7, 16, never)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := contracts.LegacyTwin(of); !ok || got != ofTwin {
		t.Fatalf("the older form of %s is %q, want the set's own %s", of, got, ofTwin)
	}
}

func TestReadWindowStartsWithTheListsInForceAndEachSessionsNewestCopy(t *testing.T) {
	var staged bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &staged); err != nil {
		t.Fatal(err)
	}
	w, err := ReadWindow(&staged, Arrangement{Name: "test", From: 44 * time.Minute, Span: 28 * time.Minute, Lead: 2 * time.Minute, Sets: 2, Faults: true})
	if err != nil {
		t.Fatal(err)
	}
	var standing []string
	for _, list := range w.Standing {
		standing = append(standing, list.Session)
	}
	if !slices.Equal(standing, []string{"a", "b"}) {
		t.Fatalf("lists in force at 42 minutes: %q, want a and b, since c's ended at 40", standing)
	}
	if w.Messages != 2 || w.Lists != 1 || w.LeadMessages != 0 {
		t.Fatalf("the window holds %d messages, %d of them in its lead, and %d lists; want those at 45, 66 and 70 minutes: 2, none and 1", w.Messages, w.LeadMessages, w.Lists)
	}
	if lists, all := w.Numbers(); lists != 4 || all != 10 {
		t.Fatalf("two sets take %d numbers for the lists in force and %d in all, want 4 and 10", lists, all)
	}
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	if got := time.Unix(0, w.Known(start)["c-1"]); !got.Equal(start.Add(-7 * time.Minute)) {
		t.Fatalf("c's newest copy before the window is at %s, want 7 minutes before %s", got, start)
	}
}

func TestReadWindowKeepsTheBusiestSessionAlone(t *testing.T) {
	var staged bytes.Buffer
	if _, err := Stage(newStageFixture(t).inputs, &staged); err != nil {
		t.Fatal(err)
	}
	w, err := ReadWindow(&staged, Arrangement{Name: "test", Span: 2 * time.Hour, Sets: 1, Faults: true, Alone: true})
	if err != nil {
		t.Fatal(err)
	}
	if w.Messages != 6 {
		t.Fatalf("b alone: %d messages, want its 6", w.Messages)
	}
	for _, r := range w.Records {
		if r.List != nil && r.List.Session != "b" {
			t.Fatalf("b alone keeps the list of %s", r.List.Session)
		}
	}
}

func TestArrangementOfNamesTheOnesThereAre(t *testing.T) {
	if a, err := ArrangementOf("busiest-2m"); err != nil || a.Sets != 16 || !a.Paced {
		t.Fatalf("busiest-2m: %+v, %v; want 16 sets at the day's pace", a, err)
	}
	if _, err := ArrangementOf("busiest"); err == nil || !strings.Contains(err.Error(), "busiest-15m") {
		t.Fatalf("an unknown arrangement: %v, want an error that names the known ones", err)
	}
}

func TestReadWindowRestsASessionByTheMailThatTheArrangementLoads(t *testing.T) {
	message := func(seq uint64, after time.Duration, subject string, to ...int32) ReplayRecord {
		return ReplayRecord{Message: &ReplayMessage{Seq: seq, Time: stageDay.Add(after), Subject: subject, To: to}}
	}
	const event = "notifications.dispatch.issue.INFRA.INFRA-1.check.state_changed"
	w, err := ReadWindow(replayOf(t, []string{"a", "b"},
		message(1, 7*time.Minute, watched, 0),
		message(2, 8*time.Minute, watched, 1),
		message(3, 8*time.Minute+30*time.Second, event, 0),
		message(4, 9*time.Minute+30*time.Second, watched, 0),
		message(5, 10*time.Minute+30*time.Second, watched, 0, 1),
	), Arrangement{Name: "test", From: 10 * time.Minute, Span: 2 * time.Minute, Lead: 2 * time.Minute, Sets: 1})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range w.Records {
		got = append(got, fmt.Sprint(r.Message.Seq, r.Rested, r.Omitted))
	}
	if want := []string{"2 [true] [false]", "4 [true] [true]", "5 [false true] [false false]"}; !slices.Equal(got, want) || w.LeadMessages != 2 {
		t.Fatalf("messages, which of their sessions had rested and which only by omission: %q with %d in the lead, want %q with 2: a's event of the fault is no mail, since the load leaves it out", got, w.LeadMessages, want)
	}
	if w.Newest[0] != stageDay.Add(7*time.Minute).UnixNano() || w.Newest[1] != 0 {
		t.Fatalf("newest mail before the lead: %v, want a's at 7 minutes and none of b's", w.Newest)
	}
}

func TestReadWindowOwesDirectMailToEachSessionButOneWhoseOwnEndCameBeforeTheLoad(t *testing.T) {
	const direct, subagents, topic = "notifications.agent.gone", "notifications.agent.subagent~Z29uZQ~worker", "notifications.team.gone"
	entry := func(minutes float64, kind string) ReplayRecord {
		return ReplayRecord{List: &ReplayList{Time: at(minutes), Session: "gone", Kind: kind, Topics: []string{direct}}}
	}
	list, end := func(minutes float64) ReplayRecord { return entry(minutes, ListKind) }, func(minutes float64) ReplayRecord { return entry(minutes, OwnEndKind) }
	const day = 500
	for _, c := range []struct {
		name    string
		entries []ReplayRecord
		subject string
		to      []int32
		want    []int32
		left    bool
	}{
		{"its own end before the load", []ReplayRecord{list(1), end(5)}, direct, []int32{0}, []int32{}, true},
		{"its own end before the load, to a subagent of it", []ReplayRecord{list(1), end(5)}, subagents, []int32{0}, []int32{}, true},
		{"its own end before the load, with another session that is owed it", []ReplayRecord{list(1), end(5)}, direct, []int32{0, 1}, []int32{1}, true},
		{"its own end just before the load", []ReplayRecord{list(1), end(7.999)}, direct, []int32{0}, []int32{}, true},
		{"its own end at the load's start", []ReplayRecord{list(1), end(8)}, direct, []int32{0}, []int32{0}, false},
		{"its own end in the lead", []ReplayRecord{list(1), end(9)}, direct, []int32{0}, []int32{0}, false},
		{"its own end in the window", []ReplayRecord{list(1), end(10.5)}, direct, []int32{0}, []int32{0}, false},
		{"a second own end in the window", []ReplayRecord{list(1), end(5), list(9), end(10.5)}, direct, []int32{0}, []int32{0}, false},
		{"a list before the load after its own end", []ReplayRecord{list(1), end(5), list(6)}, direct, []int32{0}, []int32{0}, false},
		{"a list in the load after its own end", []ReplayRecord{list(1), end(5), list(9)}, direct, []int32{0}, []int32{0}, false},
		{"a list in the load only after the message", []ReplayRecord{list(1), end(5), list(11.5)}, direct, []int32{0}, []int32{}, true},
		{"no entry of it at all", nil, direct, []int32{0}, []int32{0}, false},
		{"mail on a topic after its own end before the load", []ReplayRecord{list(1), end(5)}, topic, []int32{0}, []int32{0}, false},
		{"its own end before the load, and another session's direct mail", []ReplayRecord{list(1), end(5)}, "notifications.agent.other", []int32{0, 1}, []int32{0, 1}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			records := []ReplayRecord{{List: &ReplayList{Time: at(0), Session: "other", Kind: ListKind, Topics: []string{watched}}}}
			sent := ReplayRecord{Message: &ReplayMessage{Seq: day, Time: at(11), Subject: c.subject, To: c.to}}
			later := slices.IndexFunc(c.entries, func(r ReplayRecord) bool { return r.List.Time.After(sent.Message.Time) })
			if later < 0 {
				later = len(c.entries)
			}
			records = slices.Concat(records, c.entries[:later], []ReplayRecord{sent}, c.entries[later:])
			w, err := ReadWindow(replayOf(t, []string{"gone", "other"}, records...), Arrangement{Name: "test", From: 10 * time.Minute, Span: 2 * time.Minute, Lead: 2 * time.Minute, Sets: 3})
			if err != nil {
				t.Fatal(err)
			}
			mail := w.Records[slices.IndexFunc(w.Records, func(r WindowRecord) bool { return r.Message != nil })]
			if !slices.Equal(mail.Message.To, c.want) || len(mail.Rested) != len(c.want) || len(mail.Omitted) != len(c.want) {
				t.Errorf("the load owes the message to %v, with %d and %d signs of rest, want %v", mail.Message.To, len(mail.Rested), len(mail.Omitted), c.want)
			}
			want := EndedBefore{}
			if c.left {
				standing := uint64(3 * len(w.Standing))
				want = EndedBefore{Messages: 1, Copies: 3, Mail: []EndedBeforeMail{{Message: day, Session: "gone", LogFirst: standing + 1, LogLast: standing + 3}}}
			}
			if !reflect.DeepEqual(w.EndedBefore, want) {
				t.Errorf("left out: %+v, want %+v", w.EndedBefore, want)
			}
			if c.left && later < len(c.entries) {
				beside := w.As(&Loaded{Shared: true, Seqs: []uint64{21, 22, 23}, ListSeqs: []uint64{0, 31, 0}})
				if want := (EndedBefore{Messages: 1, Copies: 2, Mail: []EndedBeforeMail{{Message: day, Session: "gone", LogFirst: 21, LogLast: 23}}}); !reflect.DeepEqual(beside.EndedBefore, want) {
					t.Errorf("left out beside services, where the second of three sets got its list: %+v, want %+v", beside.EndedBefore, want)
				}
			}
		})
	}
}

const issueTopic = "notifications.dispatch.issue."

func listAt(at time.Duration, session, kind string, topics ...string) ReplayRecord {
	return ReplayRecord{List: &ReplayList{Time: stageDay.Add(at), Session: session, Kind: kind, Topics: append([]string{}, topics...)}}
}

func messageAt(seq uint64, at time.Duration, subject string, to ...int32) ReplayRecord {
	return ReplayRecord{Message: &ReplayMessage{Seq: seq, Time: stageDay.Add(at), Subject: subject, DataBytes: 40, HeaderNames: []string{native.HeaderNatsMsgID}, To: append([]int32{}, to...)}}
}

func TestALoadWhoseSessionsAreAwayIsOwedByTheListsAtItsStart(t *testing.T) {
	records := []ReplayRecord{
		listAt(0, "stays", ListKind, issueTopic+"DEMO.>"), listAt(0, "changes", ListKind, issueTopic+"DEMO.DEMO-1.>"), listAt(0, "ends", ListKind, issueTopic+"DEMO.>"),
		listAt(0, "returns", ListKind, issueTopic+"RETURN.>"), listAt(30*time.Minute, "returns", OwnEndKind),
		messageAt(1, 61*time.Minute, issueTopic+"DEMO-1.comment.created", 1),
		listAt(62*time.Minute, "changes", ListKind, issueTopic+"OTHER.>"), listAt(62*time.Minute, "ends", OwnEndKind), listAt(62*time.Minute, "comes", ListKind, issueTopic+"DEMO.>"), listAt(62*time.Minute, "returns", ListKind, issueTopic+"RETURN.>"),
		messageAt(2, 63*time.Minute, issueTopic+"DEMO.DEMO-1.comment.created", 0, 3),
		messageAt(3, 64*time.Minute, issueTopic+"OTHER.OTHER-1.comment.created", 1),
		messageAt(4, 65*time.Minute, "notifications.agent.ends", 2),
		messageAt(5, 66*time.Minute, "notifications.agent.comes", 3),
		messageAt(6, 67*time.Minute, "notifications.agent.returns", 4),
	}
	a := Arrangement{Name: "test", From: time.Hour, Span: time.Hour, Sets: 2, Paced: true, NoConditions: true, Away: true}
	w, err := ReadWindow(replayOf(t, []string{"stays", "changes", "ends", "comes", "returns"}, records...), a)
	if err != nil {
		t.Fatal(err)
	}
	var to [][]int32
	for _, r := range w.Records {
		if r.List != nil {
			t.Fatalf("the load holds the list %+v, which nobody writes while the sessions are away", r.List)
		}
		if to = append(to, r.Message.To); len(r.Rested) != len(r.Message.To) || len(r.Omitted) != len(r.Message.To) {
			t.Errorf("message %d is for %d sessions and says of %d whether they rested", r.Message.Seq, len(r.Message.To), len(r.Rested))
		}
	}
	if want := [][]int32{{1}, {0, 1, 2}, nil, {2}, nil, nil}; !slices.EqualFunc(to, want, slices.Equal[[]int32]) {
		t.Errorf("the messages are for %v, want %v: by the three lists at the start, and mail to a session itself where it has one", to, want)
	}
	if want := (Away{At: stageDay.Add(time.Hour), LeftOut: 8, DayCopies: 14}); w.Away != want || len(w.Standing) != 3 || w.Lists != 0 {
		t.Errorf("beside the day: %+v with %d lists at the start and %d later ones, want %+v with 3 and none", w.Away, len(w.Standing), w.Lists, want)
	}
	a.Away = false
	if w, err = ReadWindow(replayOf(t, []string{"stays", "changes", "ends", "comes", "returns"}, records...), a); err != nil || w.Lists != 4 || w.Away != (Away{}) || !slices.Equal(w.Records[len(w.Records)-1].Message.To, []int32{4}) {
		t.Errorf("with its sessions there: %v, %+v; want the day's own four lists and recipients", err, w)
	}
}

func readWindow(t *testing.T, staged *bytes.Buffer, a Arrangement) *Window {
	t.Helper()
	w, err := ReadWindow(staged, a)
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	return w
}

func replayOf(t *testing.T, sessions []string, records ...ReplayRecord) *bytes.Buffer {
	t.Helper()
	end := ReplayEnd{}
	for _, r := range records {
		if r.Message != nil {
			end.Messages++
			end.Copies += int64(len(r.Message.To))
		} else {
			end.Lists++
		}
	}
	all := append([]ReplayRecord{{Header: &ReplayHeader{Form: ReplayForm, From: stageDay, To: stageDay.Add(24 * time.Hour), Sessions: sessions}}}, records...)
	var out bytes.Buffer
	enc, err := zstd.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(enc)
	for _, r := range append(all, ReplayRecord{End: &end}) {
		if err := encoder.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return &out
}
