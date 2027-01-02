package fanouttest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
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
	follow, reached := followersOf(sessions, standing), map[string]bool{}
	for i, subject := range []string{
		"notifications.dispatch.issue.DEMO.DEMO-1.comment.created",
		"notifications.dispatch.issue.DEMO-1.comment.created",
		"notifications.dispatch.issue.DEMO.DEMO-2.comment.created",
		"notifications.dispatch.issue.DEMO.DEMO-1",
		"notifications.dispatch.issue.DEMO",
		"notifications.github.example-owner.example-repo.pr.1.comment",
		"notifications.github.example-owner.example-repo.pr.1",
		"notifications.slack.T09.C0C.message",
		"notifications.slack.T09.C0D.message",
		"notifications.agent.s11",
		"notifications.agent.DEMO.s11",
		"notifications.agent.s0",
		"notifications.agent.nobody",
	} {
		m, _, err := dayMessage(ReplayMessage{Seq: uint64(100 + i), Time: stageDay, Subject: subject, Source: "agent", DataBytes: 900}, fmt.Sprintf("pace-%d", i), 0, false, make([]byte, 2048))
		if err != nil {
			t.Fatal(err)
		}
		verdict, err := st.Apply(route.Message{LogID: "log", Seq: uint64(100 + i), StoredAt: stageDay.UnixNano(), Subject: subject, First: subject, Header: m.Header, Data: m.Data})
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
	for _, session := range []string{"s0", "s1", "s2", "s3", "s5", "s6", "s7", "s10", "s11"} {
		if !reached[session] {
			t.Errorf("no message of the table reaches %s, so it compares nothing", session)
		}
	}
}

func TestAnEntryStandsForAnEarlierChangeOnlyWithWhatThatOneChanged(t *testing.T) {
	first, demo, other := issueTopic+"FIRST.>", issueTopic+"DEMO.>", issueTopic+"OTHER.>"
	w, err := ReadWindow(replayOf(t, []string{"a"},
		listAt(0, "a", ListKind, first), messageAt(1, time.Minute, issueTopic+"DEMO.DEMO-1.comment.created"),
		listAt(2*time.Minute, "a", ListKind, first, demo), listAt(3*time.Minute, "a", ListKind, first, demo, other),
	), Arrangement{Name: "test", From: time.Second, Span: time.Hour, Sets: 1})
	if err != nil {
		t.Fatal(err)
	}
	wrote := func(seq uint64, topics ...string) route.ListEntry {
		return route.ListEntry{Session: "a", Kind: route.EntryList, Seq: seq, Topics: topics}
	}
	for _, c := range []struct {
		name    string
		entries []route.ListEntry
		stood   []uint64
		absent  int
	}{
		{"each written", []route.ListEntry{wrote(10, first, demo), wrote(20, first, demo, other)}, []uint64{10, 20}, 0},
		{"both written at once", []route.ListEntry{wrote(20, first, demo, other)}, []uint64{20, 20}, 0},
		{"the first never written", []route.ListEntry{wrote(20, first, other)}, []uint64{0, 20}, 1},
		{"the second never written", []route.ListEntry{wrote(10, first, demo)}, []uint64{10, 0}, 1},
	} {
		if seqs, absent, err := w.stood(map[string][]route.ListEntry{"a": c.entries}); err != nil || !slices.Equal(seqs, c.stood) || absent != c.absent {
			t.Errorf("%s: the changes stand at %v, %d of them nowhere, %v; want %v and %d", c.name, seqs, absent, err, c.stood, c.absent)
		}
	}
}
