package fanouttest

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestDayMessageKeepsDecodableEnvelopesAtTheirStoredSizes(t *testing.T) {
	pad := bytes.Repeat([]byte{'x'}, 2048)
	for _, size := range []int{396, 900, 1389} {
		m := ReplayMessage{Seq: 34124275, Time: stageDay, Subject: "notifications.legion.wake", Source: "envoy", DataBytes: size}
		msg, grown, err := dayMessage(m, "pace-100", 0, false, pad)
		if err != nil {
			t.Fatal(err)
		}
		if grown || len(msg.Data) != size || msg.Subject != m.Subject {
			t.Fatalf("message at %d bytes: size %d, grown %t, subject %s", size, len(msg.Data), grown, msg.Subject)
		}
		envelope, err := listenerwire.DecodeEnvelope(msg.Data)
		if err != nil {
			t.Fatalf("message at %d bytes does not decode: %v", size, err)
		}
		if envelope.Source != "envoy" || envelope.Topic != m.Subject || strings.TrimSpace(envelope.PayloadSummary) == "" {
			t.Fatalf("decoded envelope: %+v", envelope)
		}
	}
}

func TestDayMessageLeavesNonEnvelopesUnreadableAtTheirStoredSizes(t *testing.T) {
	m := ReplayMessage{Seq: 34124731, Time: stageDay, Subject: "notifications.envoy.kept.cursor.session", DataBytes: 37}
	msg, grown, err := dayMessage(m, "pace-100", 0, false, bytes.Repeat([]byte{'x'}, 2048))
	if err != nil {
		t.Fatal(err)
	}
	if grown || len(msg.Data) != 37 {
		t.Fatalf("non-envelope: %d bytes, grown %t; want 37 bytes, not grown", len(msg.Data), grown)
	}
	if _, err := listenerwire.DecodeEnvelope(msg.Data); err == nil {
		t.Fatal("a stored non-envelope became readable")
	}
}

func TestDayMessageRoutesTheStoredEnvelopeToItsListedSession(t *testing.T) {
	m := ReplayMessage{Seq: 100, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 900}
	pad := bytes.Repeat([]byte{'x'}, 2048)
	if _, _, err := dayMessage(ReplayMessage{Seq: 99, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 396}, "pace-100", 0, false, pad); err != nil {
		t.Fatal(err)
	}
	msg, _, err := dayMessage(m, "pace-100", 0, false, pad)
	if err != nil {
		t.Fatal(err)
	}
	st := route.New(FixtureLists{}, FixtureVisibility{})
	st.Load([]route.ListEntry{{Session: "a", Kind: route.EntryList, Topics: []string{watched}, Rights: FixtureRights(FixtureContext("a")), Change: 1, Seq: 1}})
	v, err := st.Apply(route.Message{LogID: strings.Repeat("a", 32), Seq: 2, StoredAt: stageDay.UnixNano(), Subject: msg.Subject, Header: msg.Header, Data: msg.Data})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Copies) != 1 || len(v.Dropped) != 0 || v.Copies[0].Session != "a" || v.Copies[0].Kind != native.SessionMailCopyKindMessage {
		t.Fatalf("route verdict: %+v; want a's message copy without a drop", v)
	}
}

func TestDayMessageOfDispatchHoldsAnEventOfItsTopicWithinItsStoredSize(t *testing.T) {
	pad := bytes.Repeat([]byte{'x'}, 2048)
	for _, c := range []struct{ subject, kind, key, project string }{
		{"notifications.dispatch.issue.INFRAS3.INFRAS3-12.comment.created", "comment.created", "INFRAS3-12", "INFRAS3"},
		{"notifications.dispatch.issue.INFRAS3-12.comment.created", "comment.created", "INFRAS3-12", "INFRAS3"},
		{"notifications.dispatch.issue.INFRAS3.INFRAS3-12.result.recorded", "result.recorded", "INFRAS3-12", "INFRAS3"},
		{"notifications.dispatch.issue.INFRAS3.INFRAS3-12.child.status", "child.status", "INFRAS3-12", "INFRAS3"},
		{"notifications.dispatch.record.INFRAS3.INFRAS3-12.step.recorded", "step.recorded", "INFRAS3-12", "INFRAS3"},
		{"notifications.dispatch.document.INFRAS3.a-slug.artifact.version", "artifact.version", "", "INFRAS3"},
		{"notifications.dispatch.project.INFRAS3.deploy.written", "deploy.written", "", "INFRAS3"},
		{"notifications.dispatch.server.started", "", "", ""},
	} {
		m := ReplayMessage{Seq: 100, Time: stageDay, Subject: c.subject, Source: "dispatch", DataBytes: 700}
		msg, _, err := dayMessage(m, "p3-100-abcdef", 0, true, pad)
		if err != nil {
			t.Fatal(err)
		}
		text := frameprojects.Read(msg.Data)
		if len(msg.Data) != m.DataBytes || text.Owner != c.project || roleframe.JSONText(text.Event["type"]) != c.kind || roleframe.JSONText(text.Event["issue_key"]) != c.key {
			t.Errorf("%s: %d bytes of the project %q (%v) with the event %s; want %d bytes, the project %q, the type %q and the issue %q", c.subject, len(msg.Data), text.Owner, text.EventErr, text.Event, m.DataBytes, c.project, c.kind, c.key)
		}
	}
}

func TestDayMessageRefusesAnEnvelopeThatCannotFitItsStoredSize(t *testing.T) {
	m := ReplayMessage{Seq: 100, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 1}
	_, _, err := dayMessage(m, "pace-100", 0, false, bytes.Repeat([]byte{'x'}, 1024))
	if err == nil || !strings.Contains(err.Error(), "stored size 1") {
		t.Fatalf("an envelope at one byte: %v; want a stored-size refusal", err)
	}
}

func TestDayMessageRefusesAnUnknownStoredHeader(t *testing.T) {
	m := ReplayMessage{Seq: 100, Time: stageDay, Subject: watched, Source: "dispatch", DataBytes: 900, HeaderNames: []string{"Unexpected"}}
	_, _, err := dayMessage(m, "pace-100", 0, false, bytes.Repeat([]byte{'x'}, 1024))
	if err == nil || !strings.Contains(err.Error(), "header Unexpected") {
		t.Fatalf("an unknown stored header: %v; want its name in the refusal", err)
	}
}

type takenLog struct {
	jetstream.JetStream
	took   []route.Message
	silent bool
	repeat bool
	refuse error
	others uint64
}

type takenAck struct {
	msg     *nats.Msg
	ok      chan *jetstream.PubAck
	refused chan error
}

func (a takenAck) Ok() <-chan *jetstream.PubAck { return a.ok }
func (a takenAck) Err() <-chan error            { return a.refused }
func (a takenAck) Msg() *nats.Msg               { return a.msg }

func (l *takenLog) PublishMsgAsync(msg *nats.Msg, _ ...jetstream.PublishOpt) (jetstream.PubAckFuture, error) {
	seq := uint64(len(l.took)+1) * (1 + l.others)
	l.took = append(l.took, route.Message{LogID: strings.Repeat("a", 32), Seq: seq, StoredAt: stageDay.UnixNano() + int64(seq), Subject: msg.Subject, Header: msg.Header, Data: msg.Data})
	ack := takenAck{msg: msg, ok: make(chan *jetstream.PubAck, 1), refused: make(chan error, 1)}
	switch {
	case l.refuse != nil:
		ack.refused <- l.refuse
	case !l.silent:
		ack.ok <- &jetstream.PubAck{Stream: bus.Stream, Sequence: seq, Duplicate: l.repeat}
	}
	return ack, nil
}

func TestThePacedLoaderNamesEachSubjectsLastNumberWithoutWaitingForIt(t *testing.T) {
	conditional := func(seq uint64, subject string) ReplayRecord {
		return ReplayRecord{Message: &ReplayMessage{Seq: seq, Time: stageDay, Subject: subject, DataBytes: 40, HeaderNames: []string{native.HeaderNatsExpectedLastSubjectSequence}}}
	}
	w, err := ReadWindow(replayOf(t, []string{"a"}, conditional(1, "notifications.envoy.kept.cursor.x"), conditional(2, "notifications.envoy.kept.cursor.y"), conditional(3, "notifications.envoy.kept.cursor.x")),
		Arrangement{Name: "test", Span: time.Hour, Sets: 2, Paced: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		none bool
		want []string
	}{{false, []string{"0", "0", "0", "0", "1", "2"}}, {true, []string{"", "", "", "", "", ""}}} {
		log := &takenLog{silent: true}
		w.Arrangement.NoConditions = c.none
		l := newLoader(t.Context(), log, w, LoadConfig{InFlight: 64, AnswerWithin: answerWithin}, 0)
		for _, r := range w.Records {
			if err := l.message(*r.Message); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for _, m := range log.took {
			got = append(got, strings.Join(m.Header[native.HeaderNatsExpectedLastSubjectSequence], ","))
		}
		if !slices.Equal(got, c.want) {
			t.Fatalf("without conditions %v: the messages name the last numbers %q, want %q", c.none, got, c.want)
		}
	}
}

func TestALoadIsRefusedBeforeItStartsWhereTheLogWouldDropOrRefuseItsMessages(t *testing.T) {
	message := func(seq uint64, headers ...string) ReplayRecord {
		return ReplayRecord{Message: &ReplayMessage{Seq: seq, Time: stageDay, Subject: "notifications.legion.wake", DataBytes: 40, HeaderNames: headers}}
	}
	for _, c := range []struct {
		name    string
		records []ReplayRecord
		want    string
	}{
		{"two messages of one id", []ReplayRecord{message(1, native.HeaderNatsMsgID), message(1, native.HeaderNatsMsgID)}, "two messages with the Nats-Msg-Id p0-1"},
		{"every condition the log knows", []ReplayRecord{message(1, native.HeaderNatsMsgID, "Nats-Expected-Stream", "Nats-Expected-Last-Sequence", "Nats-Expected-Last-Msg-Id",
			"Nats-Expected-Last-Subject-Sequence", "Nats-Expected-Last-Subject-Sequence-Subject"), message(2, native.HeaderNatsMsgID)}, ""},
	} {
		w := &Window{Arrangement: Arrangement{Sets: 2, NoConditions: true}}
		for _, r := range c.records {
			w.Records = append(w.Records, WindowRecord{ReplayRecord: r})
		}
		err := newLoader(t.Context(), &takenLog{}, w, LoadConfig{InFlight: 64, AnswerWithin: answerWithin}, 0).checkHeaders()
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	header, err := dayHeader(*message(1, "Nats-Expected-Stream", "Nats-Expected-Last-Sequence").Message, "id", 7, true)
	if err != nil || header.Get("Nats-Expected-Stream") != bus.Stream || len(header["Nats-Expected-Last-Sequence"]) != 1 || header.Get("Nats-Expected-Last-Sequence") != "" {
		t.Errorf("the headers of a load without conditions: %v, %v; want each name kept, and only the stream's value", header, err)
	}
}

func TestTheLoaderEndsAtAMessageThatTheLogTakesForAnother(t *testing.T) {
	w, err := ReadWindow(replayOf(t, []string{"a"}, ReplayRecord{Message: &ReplayMessage{Seq: 1, Time: stageDay, Subject: "notifications.legion.wake", DataBytes: 40}}), Arrangement{Name: "test", Span: time.Hour, Sets: 1, Paced: true})
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(t.Context(), &takenLog{repeat: true}, w, LoadConfig{InFlight: 64, AnswerWithin: answerWithin}, 0)
	if err := l.records(); !errors.Is(err, ErrAnswer) || l.loaded.Repeated != 1 {
		t.Fatalf("a message that the log took for one it had: %v with %d repeated, want the log's failure with 1", err, l.loaded.Repeated)
	}
}

func TestTheLoaderEndsAtAMessageThatTheLogRefuses(t *testing.T) {
	w, err := ReadWindow(replayOf(t, []string{"a"}, ReplayRecord{Message: &ReplayMessage{Seq: 1, Time: stageDay, Subject: "notifications.legion.wake", DataBytes: 40}}), Arrangement{Name: "test", Span: time.Hour, Sets: 1, Paced: true})
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(t.Context(), &takenLog{refuse: errors.New("wrong last sequence")}, w, LoadConfig{InFlight: 64, AnswerWithin: answerWithin}, 0)
	err = l.records()
	if err == nil || !strings.Contains(err.Error(), "refused notifications.legion.wake, which would be its number 1") || !errors.Is(err, ErrAnswer) || len(l.loaded.Seqs) != 1 || l.loaded.Refused != 1 {
		t.Fatalf("a refused message: %v with %d messages recorded, want an error that names it beside the record", err, len(l.loaded.Seqs))
	}
}

func TestALoaderBesideOtherWritersTakesTheNumbersThatTheLogGives(t *testing.T) {
	list := func(at time.Duration) ReplayRecord {
		return ReplayRecord{List: &ReplayList{Time: stageDay.Add(at), Session: "a", Kind: ListKind, Topics: []string{"notifications.agent.a"}}}
	}
	message := func(seq uint64, at time.Duration) ReplayRecord {
		return ReplayRecord{Message: &ReplayMessage{Seq: seq, Time: stageDay.Add(at), Subject: "notifications.agent.a", DataBytes: 40, HeaderNames: []string{native.HeaderNatsMsgID}, To: []int32{0}}}
	}
	w, err := ReadWindow(replayOf(t, []string{"a"}, list(0), message(1, time.Millisecond), list(2*time.Millisecond), message(2, 3*time.Millisecond)), Arrangement{Name: "test", Span: time.Hour, Sets: 2, Paced: true, NoConditions: true})
	if err != nil {
		t.Fatal(err)
	}
	load := func(log *takenLog, w *Window, shared bool) (*loader, error) {
		l := newLoader(t.Context(), log, w, LoadConfig{InFlight: 64, AnswerWithin: answerWithin}, 40)
		if shared {
			l.share()
		}
		return l, l.records()
	}
	log := &takenLog{others: 2}
	log.took = make([]route.Message, 20)
	l, err := load(log, w, true)
	if want := []uint64{69, 72, 81, 84}; err != nil || !slices.Equal(l.loaded.Seqs, want) || l.loaded.FirstSeq != 63 || l.loaded.LastSeq != 84 {
		t.Fatalf("beside two other writers: %v, the numbers %v from %d to %d; want %v, from 63 to 84", err, l.loaded.Seqs, l.loaded.FirstSeq, l.loaded.LastSeq, want)
	}
	if got := nats.Header(log.took[22].Header).Get(native.HeaderNatsMsgID); got != "p0-1-14" {
		t.Errorf("the first message is named %s, want the log's last number 40 in it, since the log still knows the names of an earlier load", got)
	}
	var placed []uint64
	w.As(l.loaded).each(func(_ WindowRecord, at []uint64) { placed = append(placed, at...) })
	if !slices.Equal(placed, l.loaded.Seqs) {
		t.Errorf("the window places its messages at %v, want %v", placed, l.loaded.Seqs)
	}
	log = &takenLog{others: 2}
	log.took = make([]route.Message, 20)
	if l, err := load(log, w.withoutLists(), true); err != nil || len(log.took) != 24 || l.loaded.Lists != 0 || len(l.loaded.Seqs) != 4 {
		t.Errorf("without its lists: %v, %d entries with %d lists and %d messages; want the four messages alone", err, len(log.took)-20, l.loaded.Lists, len(l.loaded.Seqs))
	}
	for _, c := range []struct {
		name   string
		log    *takenLog
		shared bool
		want   string
	}{
		{"a log that nobody else writes to, and somebody does", &takenLog{others: 40}, false, "it stored notifications.envoy.list.a-1 at " + bus.Stream + " 82, want " + bus.Stream + " 42"},
		{"a number that is not above the one before", &takenLog{}, true, "want " + bus.Stream + " 41 or a later one"},
		{"a message that the log takes for another", &takenLog{others: 99, repeat: true}, true, "which would be its number 41 or a later one, for the message at 100"},
		{"a message that the log refuses", &takenLog{refuse: errors.New("no room")}, true, "it refused notifications.envoy.list.a-0, which would be its number 41 or a later one: no room"},
	} {
		if _, err := load(c.log, w, c.shared); !errors.Is(err, ErrAnswer) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want the log's failure with %q", c.name, err, c.want)
		}
	}
}

func TestALoadBesideOtherWritersIsRefusedWhereTheyCouldSpoilIt(t *testing.T) {
	for _, c := range []struct {
		name string
		a    Arrangement
		cfg  LoadConfig
		want string
	}{
		{"conditions that name the log's last number", Arrangement{Name: "test", Sets: 1}, LoadConfig{Shared: true}, "test names the last number of a subject"},
		{"no lists in a log of its own", Arrangement{Name: "test", Sets: 1, NoConditions: true}, LoadConfig{NoLists: true}, "without its lists"},
	} {
		if _, err := Load(t.Context(), nil, &Window{Arrangement: c.a}, c.cfg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal with %q", c.name, err, c.want)
		}
	}
}

func routed(t *testing.T, w *Window) (got, want map[string][]uint64) {
	t.Helper()
	log := &takenLog{}
	l := newLoader(t.Context(), log, w, LoadConfig{InFlight: 64, AnswerWithin: answerWithin}, 0)
	if err := l.standing(); err != nil {
		t.Fatal(err)
	}
	if err := l.records(); err != nil {
		t.Fatal(err)
	}
	st := route.New(FixtureLists{}, FixtureVisibility{}, route.InstructionsFrom(stageDay.Add(-time.Hour)))
	st.Owns(func(string) bool { return true })
	got, want = map[string][]uint64{}, map[string][]uint64{}
	for _, m := range log.took {
		verdict, err := st.Apply(m)
		if err != nil {
			t.Fatalf("route %d on %s: %v", m.Seq, m.Subject, err)
		}
		for _, c := range verdict.Copies {
			got[c.Session] = append(got[c.Session], m.Seq)
		}
	}
	owed, _ := owedTo(w)
	for session, copies := range owed {
		want[session] = copies.seqs
	}
	return got, want
}

func TestASetsMailReachesItsOwnSessionsAlone(t *testing.T) {
	list := func(session string, topics ...string) ReplayRecord {
		return ReplayRecord{List: &ReplayList{Time: stageDay, Session: session, Kind: ListKind, Topics: append(topics, "notifications.agent."+session)}}
	}
	message := func(seq uint64, subject, source string, to ...int32) ReplayRecord {
		return ReplayRecord{Message: &ReplayMessage{Seq: seq, Time: stageDay.Add(time.Minute), Subject: subject, Source: source, DataBytes: 700, HeaderNames: []string{native.HeaderNatsMsgID}, To: to}}
	}
	w, err := ReadWindow(replayOf(t, []string{"a", "b"},
		list("a", "github.example-owner.example-repo.pr.1.>", "notifications.dispatch.issue.INFRA-1.>"),
		list("b", "notifications.slack.*.C0C.message", "notifications.dispatch.issue.INFRA.INFRA-1.>"),
		message(1, "notifications.github.example-owner.example-repo.pr.1.comment", "github"),
		message(2, "notifications.dispatch.issue.INFRA.INFRA-1.comment.added", "dispatch", 0, 1),
		message(3, "notifications.slack.T09.C0C.message", "slack", 1),
		message(4, "notifications.agent.a", "agent", 0),
		message(5, "notifications.dispatch.issue.INFRA.INFRA-2.comment.added", "dispatch"),
	), Arrangement{Name: "test", Span: time.Hour, Sets: 3})
	if err != nil {
		t.Fatal(err)
	}
	got, want := routed(t, w)
	if len(want) != 6 || !reflect.DeepEqual(got, want) {
		t.Fatalf("the router gives each session the messages %v, want its own set's alone: %v", got, want)
	}
}
