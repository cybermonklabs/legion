package route

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type wholeVisibility struct{}

func (wholeVisibility) Judge(Judgement) visible.Verdict { return visible.Verdict{Answer: Whole} }

func sliceOf(id string) int {
	h := fnv.New64a()
	h.Write([]byte(id))
	return int(h.Sum64() % native.FanoutSlices)
}

// BenchmarkApplyForOneSliceOfTwentyThousandSessions is one slice's step over a log of mixed
// messages, with 20,000 sessions of mixed topics, 1 in 8 of them the slice's own.
func BenchmarkApplyForOneSliceOfTwentyThousandSessions(b *testing.B) {
	const sessions = 20_000
	own := func(id string) bool { return sliceOf(id) == 0 }
	s := New(fakeLists{}, wholeVisibility{}, InstructionsFrom(start), TopicsOf(own))
	s.Owns(own)
	var seq uint64
	at := start.UnixNano()
	next := func(subject string, data []byte) Message {
		seq++
		at += 3_000_000
		return Message{LogID: "log-a", Seq: seq, StoredAt: at, Subject: subject, First: subject, Header: map[string][]string{"Nats-Msg-Id": {fmt.Sprint("msg-", seq)}}, Data: data}
	}
	for i := range sessions {
		id := fmt.Sprintf("ses_%05d", i)
		topics := []string{
			fmt.Sprintf("notifications.dispatch.issue.P%02d-%d", i%20, i/4),
			fmt.Sprintf("notifications.team.team%02d", i%50),
			fmt.Sprintf("notifications.github.org.repo%03d.>", i%300),
		}
		if i%10 == 0 {
			topics = append(topics, fmt.Sprintf("notifications.dispatch.project.P%02d.>", i%20))
		}
		if i%25 == 0 {
			topics = append(topics, "notifications.github.org.*.ci.>", fmt.Sprintf("notifications.legion.p%02d.*", i%20))
		}
		body, _ := json.Marshal(entryText{Session: id, Kind: EntryList, Topics: topics, Context: "ctx-" + id, WriteID: "w-" + id})
		if _, err := s.Apply(next(native.SessionListPrefix+id, body)); err != nil {
			b.Fatal(err)
		}
	}
	text := strings.Repeat("a line of a comment that an agent wrote, ", 30)
	var log []Message
	for i := range 4_000 {
		var subject string
		switch i % 8 {
		case 0, 1:
			subject = fmt.Sprintf("notifications.dispatch.issue.P%02d.P%02d-%d", i%20, i%20, (i*7)%5_000)
		case 2:
			subject = fmt.Sprintf("notifications.dispatch.issue.P%02d-%d", i%20, (i*11)%5_000)
		case 3:
			subject = fmt.Sprintf("notifications.team.team%02d", i%50)
		case 4:
			subject = fmt.Sprintf("notifications.github.org.repo%03d.pull_request", i%300)
		case 5:
			subject = must(native.DispatchAgentSubject(fmt.Sprintf("P%02d", i%20), fmt.Sprintf("ses_%05d", (i*13)%sessions)))
		case 6:
			subject = contracts.LegacyAgentSubject(fmt.Sprintf("ses_%05d", (i*17)%sessions))
		case 7:
			subject = fmt.Sprintf("notifications.github.org.repo%03d.ci.workflow_run", i%300)
		}
		log = append(log, Message{Subject: subject, Data: envelope(subject, "event_id", fmt.Sprint("evt-", i), "payload", text)})
	}
	copies, applied := 0, 0
	b.ReportAllocs()
	for b.Loop() {
		m := log[applied%len(log)]
		v, err := s.Apply(next(m.Subject, m.Data))
		if err != nil {
			b.Fatal(err)
		}
		applied++
		copies += len(v.Copies)
	}
	b.ReportMetric(float64(applied)/b.Elapsed().Seconds(), "msgs/s")
	b.ReportMetric(float64(copies)/float64(applied), "copies/msg")
}

// BenchmarkFollowersWithThirtyLongLists is one answer on a topic that 30 sessions of a slice follow, each with
// 267 topics.
func BenchmarkFollowersWithThirtyLongLists(b *testing.B) {
	s := New(fakeLists{}, wholeVisibility{})
	var lists []ListEntry
	for i := range 30 {
		topics := make([]string, 266, 267)
		for n := range topics {
			topics[n] = fmt.Sprintf("notifications.dispatch.issue.P%02d-%d", (i+n)%40, i*31+n*17)
		}
		id := fmt.Sprintf("ses_%05d", i)
		lists = append(lists, ListEntry{Session: id, Kind: EntryList, Topics: append(topics, "notifications.team.alpha"), Rights: rights("ctx-" + id), Seq: 1, WriteID: "w-" + id})
	}
	s.Load(lists)
	s.Begin(1)
	for b.Loop() {
		if _, followers := s.Followers("notifications.team.alpha", start.UnixNano()); len(followers) != len(lists) {
			b.Fatalf("%d followers, want %d", len(followers), len(lists))
		}
	}
}
