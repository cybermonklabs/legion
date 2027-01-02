package live_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	moved = livetest.Session
	topic = livetest.Topic
	other = "notifications.example.other"
	lane  = contracts.LegionNoticeTopicPrefix + "example" + contracts.ControllerNoticeSuffix
)

func open(t *testing.T, url string) *live.Hub { return opened(t, url, live.Open) }

func opened(t *testing.T, url string, open func([]string, natscred.TokenReader, clock.Clock) (*live.Hub, error)) *live.Hub {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(livetest.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := open([]string{url}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	return hub
}

func openRecord() native.Transfer {
	at := time.Date(2026, 12, 31, 10, 2, 11, 0, time.UTC)
	link := strings.Repeat("a", 64)
	return native.Transfer{
		State: native.TransferOpen, SessionID: moved, TransferID: strings.Repeat("1", 32), To: native.SideNative, OpenedAt: at, Log: "log-one",
		Step: native.TransferStepAsk, StepSince: at, PathLink: link, Request: &native.TransferRequest{To: native.SideNative, After: link},
		Run: strings.Repeat("2", 32),
	}
}

const brokenHeader = "NATS/1.0\r\nName value\r\n\r\n"

func TestTheRecordsAtTheHub(t *testing.T) {
	t.Parallel()
	const stream, subject = "KV_" + native.TransfersBucket, "$KV." + native.TransfersBucket + "." + moved
	read := func(t *testing.T, records sessionmove.Records) sessionmove.Entry {
		t.Helper()
		entry, err := records.Read(testwait.Context(t), moved)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	refused := func(t *testing.T, records sessionmove.Records, revision uint64, want error) {
		t.Helper()
		if _, err := records.Write(testwait.Context(t), openRecord(), revision); !errors.Is(err, want) {
			t.Errorf("the write at %d gave %v, want %v", revision, err, want)
		}
	}
	t.Run("with a broken header are damaged", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "")
		raw, err := native.EncodeTransfer(openRecord())
		if err != nil {
			t.Fatal(err)
		}
		testnats.PublishHeaderBlock(t, s.URL, "", subject, []byte(brokenHeader), raw)
		records := open(t, s.URL).Records()
		entry := testwait.Until(t, "the record to be stored", func() (sessionmove.Entry, bool) {
			entry := read(t, records)
			return entry, entry.Revision != 0
		})
		if entry.Damage == nil || entry.Record.State != "" {
			t.Errorf("a record with a broken header gave %+v", entry)
		}
		if _, err := records.Write(testwait.Context(t), openRecord(), entry.Revision); err != nil {
			t.Fatal(err)
		}
		if entry := read(t, records); entry.Damage != nil || entry.Record.TransferID != openRecord().TransferID {
			t.Errorf("the record written anew gave %+v", entry)
		}
	})
	t.Run("are read and written by their revision", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "")
		records := open(t, s.URL).Records()
		if entry := read(t, records); entry.Revision != 0 {
			t.Fatalf("no record gave %+v", entry)
		}
		for range 2 {
			first, err := records.Write(testwait.Context(t), openRecord(), 0)
			if err != nil {
				t.Fatal(err)
			}
			if entry := read(t, records); entry.Revision != first || entry.Damage != nil || entry.Record.TransferID != openRecord().TransferID {
				t.Fatalf("the record at %d gave %+v", first, entry)
			}
			refused(t, records, 0, bus.ErrSubjectExists)
			second, err := records.Write(testwait.Context(t), openRecord(), first)
			if err != nil || second <= first {
				t.Fatalf("the write at %d gave %d, %v", first, second, err)
			}
			refused(t, records, first, &jetstream.APIError{ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence})
			if err := s.Bucket(t, native.TransfersBucket).Delete(moved); err != nil {
				t.Fatal(err)
			}
			if entry := read(t, records); entry.Revision != 0 {
				t.Fatalf("a deleted record gave %+v", entry)
			}
		}
		other := s.Of("ses_other")
		other.Put(t, native.TransfersBucket, []byte("no record"))
		sessions, err := records.Sessions(testwait.Context(t))
		slices.Sort(sessions)
		equal(t, "the sessions with a record, or with one that was deleted", sessions, []string{moved, other.ID}, err)
		if revision := s.Put(t, native.TransfersBucket, []byte("no record")); read(t, records).Damage == nil || read(t, records).Revision != revision {
			t.Errorf("a damaged record gave %+v", read(t, records))
		}
	})
	t.Run("are missing", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "")
		if err := s.JS.DeleteKeyValue(native.TransfersBucket); err != nil {
			t.Fatal(err)
		}
		records := open(t, s.URL).Records()
		if _, err := records.Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrNoRecords) {
			t.Errorf("the read gave %v", err)
		}
		if _, err := records.Sessions(testwait.Context(t)); !errors.Is(err, sessionmove.ErrNoRecords) {
			t.Errorf("the list gave %v", err)
		}
		refused(t, records, 0, sessionmove.ErrNoRecords)
	})
	t.Run("are listed and not returned", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "")
		s.Put(t, native.TransfersBucket, []byte("the old record"))
		unread := bustest.StartUnreadableKeys(t, s.URL, native.TransfersBucket)
		unread.Fail(bustest.LastRead, subject, -1)
		records := open(t, unread.URL()).Records()
		if _, err := records.Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrNotReturned) {
			t.Errorf("the read gave %v", err)
		}
		refused(t, records, 0, sessionmove.ErrNotReturned)
		if entry, err := s.Bucket(t, native.TransfersBucket).Get(moved); err != nil || string(entry.Value()) != "the old record" {
			t.Errorf("the write went over the record: %v, %v", entry, err)
		}
	})
	t.Run("are not the login's to read", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "$JS.API.STREAM.MSG.GET."+stream)
		if _, err := open(t, s.URL).Records().Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrDenied) {
			t.Errorf("the read gave %v", err)
		}
	})
	t.Run("are not the login's to write", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "$KV."+native.TransfersBucket+".>")
		records := open(t, s.URL).Records()
		refused(t, records, 0, sessionmove.ErrDenied)
		if err := records.Writable(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrDenied) {
			t.Errorf("the question for the right to write gave %v", err)
		}
	})
}

func TestTheQuestionForTheRightToWriteStoresNothing(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]*livetest.Hub{"one server": livetest.Start(t, ""), "three servers": livetest.StartThree(t)} {
		records := open(t, s.URL).Records()
		asks := func(when string) {
			t.Helper()
			if err := records.Writable(testwait.Context(t), moved); err != nil {
				t.Errorf("%s, %s a record: %v", name, when, err)
			}
		}
		asks("without")
		s.Put(t, native.TransfersBucket, []byte("a record"))
		asks("with")
		info, err := s.JS.StreamInfo("KV_" + native.TransfersBucket)
		if err != nil {
			t.Fatal(err)
		}
		if info.State.LastSeq != 1 {
			t.Errorf("%s: the bucket's last number is %d, want 1", name, info.State.LastSeq)
		}
	}
}

func TestALoginThatMayNotHearItsAnswersIsDenied(t *testing.T) {
	t.Parallel()
	records := open(t, livetest.Start(t, natsgrant.SessionMoveInbox+".>").URL).Records()
	for range 2 {
		if _, err := records.Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrDenied) {
			t.Errorf("the read gave %v", err)
		}
	}
}

func TestWhatTheOldSideCanNameAndBring(t *testing.T) {
	t.Parallel()
	old := new(live.Hub).OldSide()
	if !old.CanName(moved) || old.CanName("team/worker") {
		t.Errorf("the old side can name %q: %t, and team/worker: %t", moved, old.CanName(moved), old.CanName("team/worker"))
	}
	for topic, brings := range map[string]bool{topic: true, "notifications.github.>": true, "notifications.>": false, "notifications.*.example": false} {
		if old.Brings(moved, topic) != brings {
			t.Errorf("the old side brings %s: %t, want %t", topic, !brings, brings)
		}
	}
}

func TestTheOldSideAtTheHub(t *testing.T) {
	t.Parallel()
	list := func(topics ...string) store.Interest {
		return store.Interest{SessionID: moved, MachineID: "machine", UpdatedAt: 1, Topics: topics}
	}
	long := make([]string, 2000)
	for i := range long {
		long[i] = fmt.Sprintf("notifications.example.%0100d", i)
	}
	place := func(seq uint64, source native.StartSource) sessionmove.OldState {
		return sessionmove.OldState{Log: "log-one", First: 1, Place: &sessionmove.Place{Seq: seq, Source: source}, Topics: []string{topic}}
	}
	lost := func(why native.FloorUnknownReason) sessionmove.OldState {
		return sessionmove.OldState{Log: "log-one", First: 1, Lost: why, Topics: []string{topic}}
	}
	missing := time.Date(2026, 12, 30, 4, 12, 11, 0, time.UTC)
	returned := func(told sessionmove.Told) sessionmove.OldState {
		state := place(1, native.StartSourceNote)
		state.Place.Stay, state.TopicsStay, state.Told = 2, 2, told
		return state
	}
	comesBack := func(t *testing.T, s *livetest.Hub, told bool) {
		s.Mail(t, other)
		s.Note(t, bus.SessionResumeRecord{Floor: 1, StreamID: "log-one", Since: time.Now().Add(-time.Minute), Stay: 2})
		row := list(topic)
		row.Stay = 2
		s.Put(t, bus.InterestBucket, row)
		s.Put(t, bus.KnownSessionBucket, session.KnownSession{SessionID: moved, LastSeen: 1, Returned: &session.KnownReturn{Stay: 2, Told: told, LostSince: missing}})
	}
	owesNothing := func(t *testing.T, s *livetest.Hub) {
		s.Mail(t, topic)
		s.Consumer(t, livetest.FixedName(t), 1, 1)
		s.Mail(t, other, other)
	}
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, s *livetest.Hub)
		url  func(t *testing.T, s *livetest.Hub) string
		want sessionmove.OldState
		list error
	}{
		{name: "a message was not confirmed", want: place(2, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, topic, other, topic, topic)
			s.Consumer(t, livetest.FixedName(t), 2, 1)
			s.Seen(t, time.Hour)
		}},
		{name: "a message was not delivered", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, topic, other, topic)
			s.Consumer(t, livetest.FixedName(t), 1, 1)
			s.Seen(t, time.Hour)
		}},
		{name: "the consumer has a name of its own", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, topic, topic)
			s.Put(t, consumernames.SessionBucket, consumernames.Record{Key: moved, Current: livetest.FixedName(t) + "-2"})
			s.Consumer(t, livetest.FixedName(t)+"-2", 1, 1)
		}},
		{name: "it owes nothing, seen 68 hours ago", want: place(3, native.StartSourceLogEnd), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			s.Seen(t, 68*time.Hour)
		}},
		{name: "it owes nothing, seen 70 hours ago", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			s.Seen(t, 70*time.Hour)
		}},
		{name: "it owes nothing, and nobody knows when it was seen", want: place(1, native.StartSourceServer), set: owesNothing},
		{name: "it owes nothing, and the record of when it was seen names another session", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			s.Put(t, bus.KnownSessionBucket, session.KnownSession{SessionID: "ses_other", LastSeen: time.Now().UnixMilli()})
		}},
		{name: "it owes nothing, and a piece of when it was seen is missing", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			pieces := s.PutInPieces(t, bus.KnownSessionBucket, session.KnownSession{SessionID: moved, LastSeen: time.Now().UnixMilli(), Topics: long})
			if err := s.Bucket(t, bus.KnownSessionBucket).Purge(pieces[1]); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "it owes nothing, seen now in pieces", want: place(3, native.StartSourceLogEnd), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			s.PutInPieces(t, bus.KnownSessionBucket, session.KnownSession{SessionID: moved, LastSeen: time.Now().UnixMilli(), Topics: long})
		}},
		{name: "it owes nothing, and mail comes after the last messages on its topics were read", want: place(3, native.StartSourceLogEnd), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			s.Seen(t, time.Hour)
		}, url: func(t *testing.T, s *livetest.Hub) string { return mailsBeforeTheReadOfTheLastVisit(t, s) }},
		{name: "its server has not got the last message yet", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			owesNothing(t, s)
			s.Mail(t, topic)
			s.Seen(t, time.Hour)
		}, url: func(t *testing.T, s *livetest.Hub) string { return behind(t, s) }},
		{name: "a message is confirmed after the first read of the log", want: place(2, native.StartSourceServer), set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, topic)
			s.Consumer(t, livetest.FixedName(t), 1, 1)
		}, url: func(t *testing.T, s *livetest.Hub) string { return confirmsOneMore(t, s) }},
		{name: "a place past the end of the log, seen now", want: lost(native.FloorUnknownStreamReplaced), set: func(t *testing.T, s *livetest.Hub) {
			pastTheEnd(t, s)
			s.Seen(t, time.Hour)
		}},
		{name: "a place past the end of the log, seen by nobody", want: lost(native.FloorUnknownStreamReplaced), set: pastTheEnd},
		{name: "a note past the end of the log", want: lost(native.FloorUnknownStreamReplaced), set: func(t *testing.T, s *livetest.Hub) {
			s.Note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
		}},
		{name: "the listener's note", want: place(7, native.StartSourceNote), set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, slices.Repeat([]string{other}, 7)...)
			s.Note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
		}},
		{name: "the listener's note of a message that has left the log", want: place(7, native.StartSourceNote), set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, slices.Repeat([]string{other}, 7)...)
			s.Note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
			if err := s.JS.DeleteMsg(bus.Stream, 7); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the listener's note of a message with a broken header", want: place(1, native.StartSourceNote), set: func(t *testing.T, s *livetest.Hub) {
			mailWithABrokenHeader(t, s, other)
			s.Note(t, bus.SessionResumeRecord{Floor: 1, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
		}},
		{name: "it owes nothing, and its last message has a broken header", want: place(3, native.StartSourceLogEnd), set: func(t *testing.T, s *livetest.Hub) {
			mailWithABrokenHeader(t, s, topic)
			s.Consumer(t, livetest.FixedName(t), 1, 1)
			s.Mail(t, other, other)
			s.Seen(t, time.Hour)
		}},
		{name: "the notes of a stay after a return", want: returned(sessionmove.Told{Stay: 2, LostSince: missing}), set: func(t *testing.T, s *livetest.Hub) {
			comesBack(t, s, true)
		}},
		{name: "a letter about a return that is not out yet", want: returned(sessionmove.Told{}), set: func(t *testing.T, s *livetest.Hub) {
			comesBack(t, s, false)
		}},
		{name: "a note that is too old", want: lost(native.FloorUnknownExpired), set: func(t *testing.T, s *livetest.Hub) {
			s.Note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-contracts.DeliveryDuplicateWindow)})
		}},
		{name: "a note of another log", want: lost(native.FloorUnknownStreamReplaced), set: func(t *testing.T, s *livetest.Hub) {
			s.Note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-zero"})
		}},
		{name: "neither consumer nor note", want: lost(native.FloorUnknownConsumerMissing), set: func(t *testing.T, s *livetest.Hub) { s.Mail(t, other) }},
		{name: "neither consumer nor note, and the log begins later", want: sessionmove.OldState{Log: "log-one", First: 3, Lost: native.FloorUnknownConsumerMissing, Topics: []string{topic}}, set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, other, other, other)
			if err := s.JS.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: 3}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a list in pieces", want: sessionmove.OldState{Log: "log-one", First: 1, Lost: native.FloorUnknownConsumerMissing, Topics: long}, set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, other)
			s.PutInPieces(t, bus.InterestBucket, list(long...))
		}},
		{name: "a piece of the list is missing", want: lost(native.FloorUnknownConsumerMissing), list: kvchunk.ErrDamaged, set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, other)
			pieces := s.PutInPieces(t, bus.InterestBucket, list(long...))
			if err := s.Bucket(t, bus.InterestBucket).Purge(pieces[1]); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no list", want: lost(native.FloorUnknownConsumerMissing), list: nats.ErrKeyNotFound, set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, other)
			if err := s.Bucket(t, bus.InterestBucket).Delete(moved); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a list of another session", want: lost(native.FloorUnknownConsumerMissing), list: store.ErrInterestUnbound, set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, other)
			s.Put(t, bus.InterestBucket, store.Interest{SessionID: "ses_other", MachineID: "machine", UpdatedAt: 1, Topics: []string{topic}})
		}},
		{name: "a lane with mail and one without", set: func(t *testing.T, s *livetest.Hub) {
			s.Mail(t, lane, lane)
			s.Put(t, bus.InterestBucket, list(lane, laneOf("empty")))
		}, want: sessionmove.OldState{Log: "log-one", First: 1, Lost: native.FloorUnknownConsumerMissing, Topics: []string{lane, laneOf("empty")},
			Lanes: map[string]sessionmove.Lane{lane: {Held: 2}, laneOf("empty"): {}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := livetest.Start(t, "", staleInfo)
			s.Put(t, bus.InterestBucket, list(topic))
			tc.set(t, s)
			url := s.URL
			if tc.url != nil {
				url = tc.url(t, s)
			}
			got, err := open(t, url).OldSide().Look(testwait.Context(t), moved)
			if err != nil || got.PlaceErr != nil || !errors.Is(got.ListErr, tc.list) {
				t.Fatalf("the look gave %v, %v and %v", err, got.PlaceErr, got.ListErr)
			}
			if tc.list != nil {
				tc.want.Topics = nil
			}
			got.ListErr = nil
			if want, gotten := asText(t, tc.want), asText(t, got); gotten != want {
				t.Errorf("the look gave\n%s\nwant\n%s", gotten, want)
			}
		})
	}
}

func pastTheEnd(t *testing.T, s *livetest.Hub) {
	t.Helper()
	s.Mail(t, topic, other, topic)
	if _, err := s.JS.AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Durable: livetest.FixedName(t), FilterSubjects: []string{topic}, AckPolicy: nats.AckExplicitPolicy, MemoryStorage: true,
		DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: 50,
	}); err != nil {
		t.Fatal(err)
	}
}

func mailsBeforeTheReadOfTheLastVisit(t *testing.T, s *livetest.Hub) string {
	t.Helper()
	var once sync.Once
	return testnats.StartPublishRewriteRelayOn(t, s.URL, "$JS.API.STREAM.MSG.GET.KV_"+bus.KnownSessionBucket, func(data []byte) (_ []byte, err error) {
		once.Do(func() { _, err = s.JS.Publish(topic, []byte(livetest.Words)) })
		return data, err
	}).URL()
}

func confirmsOneMore(t *testing.T, s *livetest.Hub) string {
	t.Helper()
	name := livetest.FixedName(t)
	reader, err := s.JS.PullSubscribe("", name, nats.Bind(bus.Stream, name))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	var once sync.Once
	relay := testnats.StartPublishRewriteRelayOn(t, s.URL, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name, func(data []byte) (_ []byte, err error) {
		once.Do(func() {
			var messages []*nats.Msg
			if _, err = s.JS.Publish(topic, []byte(livetest.Words)); err == nil {
				messages, err = reader.Fetch(1, nats.Context(ctx))
			}
			for _, message := range messages {
				err = message.AckSync(nats.Context(ctx))
			}
		})
		return data, err
	})
	return relay.URL()
}

func TestAStoredValueThatDoesNotDecodeIsNotQuoted(t *testing.T) {
	t.Parallel()
	for what, damage := range map[string]func(t *testing.T, s *livetest.Hub){
		"the listener's note": func(t *testing.T, s *livetest.Hub) {
			if _, err := s.JS.Publish(bus.SessionResumeSubject(moved), []byte(livetest.Words)); err != nil {
				t.Fatal(err)
			}
		},
		"the listener's note, by its time": func(t *testing.T, s *livetest.Hub) {
			if _, err := s.JS.Publish(bus.SessionResumeSubject(moved), []byte(`{"floor":1,"stream_id":"log-one","since":"`+livetest.Words+`"}`)); err != nil {
				t.Fatal(err)
			}
		},
		"the name of the consumer": func(t *testing.T, s *livetest.Hub) {
			s.Put(t, consumernames.SessionBucket, map[string]int{livetest.Words: 1})
		},
		"the topics": func(t *testing.T, s *livetest.Hub) {
			s.Put(t, bus.InterestBucket, store.Interest{SessionID: livetest.Words, MachineID: "machine", UpdatedAt: 1})
		},
		"the topics, by the layout of their pieces": func(t *testing.T, s *livetest.Hub) {
			s.Put(t, bus.InterestBucket, map[string]any{"chunked": map[string]string{"generation": livetest.Words}})
		},
	} {
		s := livetest.Start(t, "")
		s.Put(t, bus.InterestBucket, store.Interest{SessionID: moved, MachineID: "machine", UpdatedAt: 1, Topics: []string{topic}})
		damage(t, s)
		state, err := open(t, s.URL).OldSide().Look(testwait.Context(t), moved)
		if err != nil {
			t.Fatal(err)
		}
		if fault := errors.Join(state.PlaceErr, state.ListErr); fault == nil || !strings.HasSuffix(fault.Error(), ": the stored value does not decode") || strings.Contains(fault.Error(), livetest.Words) {
			t.Errorf("%s gave %v", what, fault)
		}
	}
}

func laneOf(project string) string {
	return contracts.LegionNoticeTopicPrefix + project + contracts.ControllerNoticeSuffix
}

func asText(t *testing.T, state sessionmove.OldState) string {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const staleInfo = "stale.info"

func behind(t *testing.T, s *livetest.Hub) string {
	t.Helper()
	info := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + livetest.FixedName(t)
	_, err := s.Admin.Subscribe(staleInfo, func(asked *nats.Msg) {
		answer, err := s.Admin.RequestWithContext(testwait.Context(t), info, nil)
		var fields map[string]any
		if err == nil {
			err = json.Unmarshal(answer.Data, &fields)
		}
		if fields["num_pending"] != 1.0 {
			err = errors.Join(err, fmt.Errorf("the consumer has %v waiting, want 1", fields["num_pending"]))
		}
		fields["num_pending"] = 0
		raw, marshalled := json.Marshal(fields)
		if err := errors.Join(err, marshalled, asked.Respond(raw)); err != nil {
			t.Error(err)
		}
	})
	if err == nil {
		err = s.Admin.Flush()
	}
	if err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, s.URL, info)
	relay.Misdirect(0, 1<<30, staleInfo)
	return relay.URL()
}

func TestAChangeOfTheConsumerIsNoPlaceAndNoEnd(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "")
	hub := open(t, s.URL)
	gone := func(want bool, when string) {
		t.Helper()
		if got, err := hub.OldSide().Gone(testwait.Context(t), moved); err != nil || got != want {
			t.Errorf("%s the consumer is gone: %t, %v", when, got, err)
		}
	}
	gone(true, "without a record")
	record := consumernames.Record{Key: moved, Current: livetest.FixedName(t) + "-2", Op: &consumernames.Op{Kind: consumernames.OpDelete, ReservedAt: time.Now(), Old: livetest.FixedName(t) + "-2"}}
	s.Put(t, consumernames.SessionBucket, record)
	gone(false, "while the listener deletes it")
	if state, err := hub.OldSide().Look(testwait.Context(t), moved); err != nil || !errors.Is(state.PlaceErr, sessionmove.ErrChanging) {
		t.Errorf("the look gave %+v, %v", state, err)
	}
	record.Op = nil
	s.Put(t, consumernames.SessionBucket, record)
	s.Consumer(t, livetest.FixedName(t), 0, 0)
	gone(false, "with the one of the fixed name")
	if err := s.JS.DeleteConsumer(bus.Stream, livetest.FixedName(t)); err != nil {
		t.Fatal(err)
	}
	gone(true, "after its delete")
}

func TestTheCommandNamesWhyTheListenerKeepsTheConsumer(t *testing.T) {
	t.Parallel()
	fresh := livetest.FixedName(t) + "-2"
	own := nats.ConsumerConfig{Durable: fresh, FilterSubjects: []string{topic}, AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: 3, Metadata: consumernames.SessionNaming().Metadata(moved)}
	with := func(change func(*nats.ConsumerConfig)) *nats.ConsumerConfig {
		config := own
		change(&config)
		return &config
	}
	creates := consumernames.Record{Key: moved, Start: 3, Op: &consumernames.Op{Kind: consumernames.OpCreate, Candidate: fresh, CreateWithin: 5 * time.Second, ReservedAt: time.Now()}}
	for _, tc := range []struct {
		name   string
		record consumernames.Record
		stands *nats.ConsumerConfig
		says   string
	}{
		{"it belongs to no session", consumernames.Record{Key: moved, Current: fresh}, with(func(c *nats.ConsumerConfig) { c.Metadata = nil }), "carries envoy."},
		{"the open create asked for another start", creates, with(func(c *nats.ConsumerConfig) { c.DeliverPolicy, c.OptStartSeq = nats.DeliverAllPolicy, 0 }), "its deliver policy is all, not by start sequence"},
		{"the listener creates none such", creates, with(func(c *nats.ConsumerConfig) { c.MemoryStorage = true }), "has mem_storage true, not none"},
		{"it is the session's", consumernames.Record{Key: moved, Current: fresh}, &own, ""},
		{"it is the open create's", creates, &own, ""},
		{"the open create has made nothing", creates, nil, ""},
	} {
		s := livetest.Start(t, "")
		s.Put(t, consumernames.SessionBucket, tc.record)
		if tc.stands != nil {
			if _, err := s.JS.AddConsumer(bus.Stream, tc.stands); err != nil {
				t.Fatal(err)
			}
		}
		gone, err := open(t, s.URL).OldSide().Gone(testwait.Context(t), moved)
		if gone || (err == nil) != (tc.says == "") || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: gone %t and %v, want %q", tc.name, gone, err, tc.says)
		}
	}
}

func TestANameThatNobodyCanReadIsNoAnswer(t *testing.T) {
	t.Parallel()
	for what, hide := range map[string]func(t *testing.T, s *livetest.Hub) (url string){
		"the server lists the record and does not return it": func(t *testing.T, s *livetest.Hub) string {
			return returnsNone(t, s.URL, "KV_"+consumernames.SessionBucket, func(storedRequest) bool { return true })
		},
		"somebody deleted the record": func(t *testing.T, s *livetest.Hub) string {
			if err := s.Bucket(t, consumernames.SessionBucket).Delete(moved); err != nil {
				t.Fatal(err)
			}
			return s.URL
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			s := livetest.Start(t, "", "_INBOX.>")
			s.Mail(t, topic, topic)
			fresh := livetest.FixedName(t) + "-2"
			s.Put(t, consumernames.SessionBucket, consumernames.Record{Key: moved, Current: fresh})
			s.Consumer(t, fresh, 1, 1)
			old := open(t, hide(t, s)).OldSide()
			state, err := old.Look(testwait.Context(t), moved)
			if err != nil || state.PlaceErr == nil {
				t.Errorf("the look gave %q and %v, and the consumer %s stands", placeText(state), err, fresh)
			}
			if gone, err := old.Gone(testwait.Context(t), moved); gone || err == nil {
				t.Errorf("the consumer %s stands, and the command reads gone %t and %v", fresh, gone, err)
			}
		})
	}
}

func TestAPlaceWhoseMessageIsListedAndNotReturnedIsNotJudged(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "", "_INBOX.>")
	s.Mail(t, slices.Repeat([]string{other}, 7)...)
	s.Note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
	url := returnsNone(t, s.URL, bus.Stream, func(asked storedRequest) bool { return asked.Seq == 7 && asked.Next == "" })
	if state, err := open(t, url).OldSide().Look(testwait.Context(t), moved); err != nil || state.PlaceErr == nil {
		t.Errorf("the look gave %q and %v, and nobody can tell when message 7 was stored", placeText(state), err)
	}
}

func mailWithABrokenHeader(t *testing.T, s *livetest.Hub, subject string) {
	t.Helper()
	before, err := s.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	testnats.PublishHeaderBlock(t, s.URL, "", subject, []byte("NATS/1.0\r\nName value\r\n\r\n"), []byte(livetest.Words))
	testwait.Until(t, "the message with the broken header to be stored", func() (uint64, bool) {
		now, err := s.JS.StreamInfo(bus.Stream)
		return before.State.LastSeq, err == nil && now.State.LastSeq > before.State.LastSeq
	})
}

type storedRequest struct {
	Seq   uint64     `json:"seq"`
	Last  string     `json:"last_by_subj"`
	Next  string     `json:"next_by_subj"`
	Since *time.Time `json:"start_time"`
}

func returnsNone(t *testing.T, target, stream string, of func(storedRequest) bool) (url string) {
	t.Helper()
	return testnats.ChangeAnswersOn(t, target, "$JS.API.STREAM.MSG.GET."+stream, func(request []byte, answer map[string]any) error {
		var asked storedRequest
		if err := json.Unmarshal(request, &asked); err != nil || !of(asked) {
			return err
		}
		delete(answer, "message")
		answer["error"] = map[string]any{"code": 404, "err_code": jetstream.JSErrCodeMessageNotFound, "description": "no message found"}
		return nil
	})
}

func TestWhatTheLoginMayNotReadIsNoAnswer(t *testing.T) {
	t.Parallel()
	for bucket, of := range map[string]func(sessionmove.OldState) error{
		bus.InterestBucket:          func(state sessionmove.OldState) error { return state.ListErr },
		consumernames.SessionBucket: func(state sessionmove.OldState) error { return state.PlaceErr },
	} {
		s := livetest.Start(t, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
		if state, err := open(t, s.URL).OldSide().Look(testwait.Context(t), moved); err != nil || !errors.Is(of(state), sessionmove.ErrDenied) {
			t.Errorf("without the read of %s the look gave %+v, %v", bucket, state, err)
		}
	}
	s := livetest.Start(t, "$JS.API.STREAM.INFO."+bus.Stream)
	if _, err := open(t, s.URL).OldSide().Look(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrDenied) {
		t.Errorf("without the log's info the look gave %v", err)
	}
}

func TestALaneThatNobodyCanCountHasAnError(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "")
	s.Put(t, bus.InterestBucket, store.Interest{SessionID: moved, MachineID: "machine", UpdatedAt: 1, Topics: []string{lane}})
	relay := testnats.StartUnansweredSubjectInfoRelayOn(t, s.URL, bus.Stream, lane)
	relay.Arm(1 << 30)
	state, err := open(t, relay.URL()).OldSide().Look(testwait.Context(t), moved)
	if err != nil || state.Lanes[lane].Err == nil {
		t.Errorf("the look gave %+v, %v", state, err)
	}
}
