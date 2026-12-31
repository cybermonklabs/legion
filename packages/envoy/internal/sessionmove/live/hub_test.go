package live_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	moved = "ses_moved"
	topic = "notifications.example.mail"
	other = "notifications.example.other"
	lane  = contracts.LegionNoticeTopicPrefix + "example" + contracts.ControllerNoticeSuffix
	token = "the-token-of-the-tool"
)

type stand struct {
	url   string
	admin *nats.Conn
	js    nats.JetStreamContext
}

// start serves the log under the identity log-one and every bucket that a move reads or writes. The
// tool logs in with the grant that natsgrant gives it, less what without names, and with what also adds.
func start(t *testing.T, without string, also ...string) *stand {
	t.Helper()
	granted := natsgrant.SessionMove()
	allowed := slices.DeleteFunc(slices.Concat(granted.Publish, also), func(subject string) bool { return subject == without })
	if without != "" && len(allowed) != len(granted.Publish)+len(also)-1 {
		t.Fatalf("the grant holds no %s", without)
	}
	grant := testnats.Grant{Publish: testnats.GrantRules{Allow: allowed}, Subscribe: testnats.GrantRules{Allow: granted.Subscribe}}
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\njetstream {}\nauthorization { users = [ { user: admin, password: admin }, { user: %q, password: %q, permissions: %s } ] }\n",
		kvchunktest.MaxPayload, natscred.ServiceUser, token, grant.Config()), []string{"-js"}, false)
	admin, err := nats.Connect(url, nats.UserInfo("admin", "admin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	s := &stand{url: url, admin: admin, js: js}
	if _, err := js.AddStream(s.logConfig("log-one")); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{native.TransfersBucket, consumernames.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *stand) logConfig(identity string) *nats.StreamConfig {
	return &nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: identity}}
}

func open(t *testing.T, url string) *live.Hub {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := live.Open([]string{url}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	return hub
}

func (s *stand) bucket(t *testing.T, name string) nats.KeyValue {
	t.Helper()
	kv, err := s.js.KeyValue(name)
	if err != nil {
		t.Fatal(err)
	}
	return kv
}

func (s *stand) put(t *testing.T, bucket string, value any) uint64 {
	t.Helper()
	raw, isRaw := value.([]byte)
	if !isRaw {
		var err error
		if raw, err = json.Marshal(value); err != nil {
			t.Fatal(err)
		}
	}
	revision, err := s.bucket(t, bucket).Put(moved, raw)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// putInPieces stores value as the listener stores one that is longer than a message, and gives the
// keys of its pieces.
func (s *stand) putInPieces(t *testing.T, bucket string, value any) []string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), s.admin, s.js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	written, err := kvchunk.Write(testwait.Context(t), kv, moved, raw, nil, kvchunk.Layout{}, func(ctx context.Context, kv bus.KeyValue, head []byte) (uint64, error) {
		return kv.PutWithin(ctx, moved, head)
	}, time.Now, slog.Default(), "record", nil)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("store a value in pieces: %+v, %v", written, err)
	}
	return written.Layout.Keys()
}

func (s *stand) mail(t *testing.T, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		if _, err := s.js.Publish(subject, []byte("the text of a message")); err != nil {
			t.Fatal(err)
		}
	}
}

// consumer makes the session's consumer under name, delivers what it gets and confirms the first
// confirmed of it.
func (s *stand) consumer(t *testing.T, name string, delivered, confirmed int) {
	t.Helper()
	if _, err := s.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: name, FilterSubjects: []string{topic, other + ".too"}, AckPolicy: nats.AckExplicitPolicy, MemoryStorage: true}); err != nil {
		t.Fatal(err)
	}
	if delivered == 0 {
		return
	}
	reader, err := s.js.PullSubscribe("", name, nats.Bind(bus.Stream, name))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := reader.Fetch(delivered, nats.Context(testwait.Context(t)))
	if err != nil || len(messages) != delivered {
		t.Fatalf("got %d messages, %v", len(messages), err)
	}
	for _, message := range messages[:confirmed] {
		if err := message.AckSync(nats.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
}

func fixedName(t *testing.T) string {
	t.Helper()
	name, valid := bus.SessionConsumerName(moved)
	if !valid {
		t.Fatal("the session's id names no consumer")
	}
	return name
}

func (s *stand) seen(t *testing.T, ago time.Duration) {
	t.Helper()
	s.put(t, bus.KnownSessionBucket, session.KnownSession{SessionID: moved, LastSeen: time.Now().Add(-ago).UnixMilli()})
}

func (s *stand) note(t *testing.T, note bus.SessionResumeRecord) {
	t.Helper()
	raw, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.js.Publish(bus.SessionResumeSubject(moved), raw); err != nil {
		t.Fatal(err)
	}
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
	t.Run("are read and written by their revision", func(t *testing.T) {
		t.Parallel()
		s := start(t, "")
		records := open(t, s.url).Records()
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
			refused(t, records, 0, sessionmove.ErrRevision)
			second, err := records.Write(testwait.Context(t), openRecord(), first)
			if err != nil || second <= first {
				t.Fatalf("the write at %d gave %d, %v", first, second, err)
			}
			refused(t, records, first, sessionmove.ErrRevision)
			if err := s.bucket(t, native.TransfersBucket).Delete(moved); err != nil {
				t.Fatal(err)
			}
			if entry := read(t, records); entry.Revision != 0 {
				t.Fatalf("a deleted record gave %+v", entry)
			}
		}
		if revision := s.put(t, native.TransfersBucket, []byte("no record")); read(t, records).Damage == nil || read(t, records).Revision != revision {
			t.Errorf("a damaged record gave %+v", read(t, records))
		}
	})
	t.Run("are missing", func(t *testing.T) {
		t.Parallel()
		s := start(t, "")
		if err := s.js.DeleteKeyValue(native.TransfersBucket); err != nil {
			t.Fatal(err)
		}
		records := open(t, s.url).Records()
		if _, err := records.Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrNoRecords) {
			t.Errorf("the read gave %v", err)
		}
		refused(t, records, 0, sessionmove.ErrNoRecords)
	})
	t.Run("are listed and not returned", func(t *testing.T) {
		t.Parallel()
		s := start(t, "")
		s.put(t, native.TransfersBucket, []byte("the old record"))
		unread := bustest.StartUnreadableKeys(t, s.url, native.TransfersBucket)
		unread.Fail(bustest.LastRead, subject, -1)
		records := open(t, unread.URL()).Records()
		if _, err := records.Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrNotReturned) {
			t.Errorf("the read gave %v", err)
		}
		refused(t, records, 0, sessionmove.ErrNotReturned)
		if entry, err := s.bucket(t, native.TransfersBucket).Get(moved); err != nil || string(entry.Value()) != "the old record" {
			t.Errorf("the write went over the record: %v, %v", entry, err)
		}
	})
	t.Run("are not the login's to read", func(t *testing.T) {
		t.Parallel()
		s := start(t, "$JS.API.STREAM.MSG.GET."+stream)
		if _, err := open(t, s.url).Records().Read(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrDenied) {
			t.Errorf("the read gave %v", err)
		}
	})
	t.Run("are not the login's to write", func(t *testing.T) {
		t.Parallel()
		s := start(t, "$KV."+native.TransfersBucket+".>")
		refused(t, open(t, s.url).Records(), 0, sessionmove.ErrDenied)
	})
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
	owesNothing := func(t *testing.T, s *stand) {
		s.mail(t, topic)
		s.consumer(t, fixedName(t), 1, 1)
		s.mail(t, other, other)
	}
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, s *stand)
		url  func(t *testing.T, s *stand) string
		want sessionmove.OldState
		list error
	}{
		{name: "a message was not confirmed", want: place(2, native.StartSourceServer), set: func(t *testing.T, s *stand) {
			s.mail(t, topic, other, topic, topic)
			s.consumer(t, fixedName(t), 2, 1)
			s.seen(t, time.Hour)
		}},
		{name: "a message was not delivered", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *stand) {
			s.mail(t, topic, other, topic)
			s.consumer(t, fixedName(t), 1, 1)
			s.seen(t, time.Hour)
		}},
		{name: "the consumer has a name of its own", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *stand) {
			s.mail(t, topic, topic)
			s.put(t, consumernames.SessionBucket, consumernames.Record{Key: moved, Current: fixedName(t) + "-2"})
			s.consumer(t, fixedName(t)+"-2", 1, 1)
		}},
		{name: "it owes nothing, seen 68 hours ago", want: place(3, native.StartSourceLogEnd), set: func(t *testing.T, s *stand) {
			owesNothing(t, s)
			s.seen(t, 68*time.Hour)
		}},
		{name: "it owes nothing, seen 70 hours ago", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *stand) {
			owesNothing(t, s)
			s.seen(t, 70*time.Hour)
		}},
		{name: "it owes nothing, and nobody knows when it was seen", want: place(1, native.StartSourceServer), set: owesNothing},
		{name: "it owes nothing, and a piece of when it was seen is missing", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *stand) {
			owesNothing(t, s)
			pieces := s.putInPieces(t, bus.KnownSessionBucket, session.KnownSession{SessionID: moved, LastSeen: time.Now().UnixMilli(), Topics: long})
			if err := s.bucket(t, bus.KnownSessionBucket).Purge(pieces[1]); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "it owes nothing, seen now in pieces", want: place(3, native.StartSourceLogEnd), set: func(t *testing.T, s *stand) {
			owesNothing(t, s)
			s.putInPieces(t, bus.KnownSessionBucket, session.KnownSession{SessionID: moved, LastSeen: time.Now().UnixMilli(), Topics: long})
		}},
		{name: "its server has not got the last message yet", want: place(1, native.StartSourceServer), set: func(t *testing.T, s *stand) {
			owesNothing(t, s)
			s.mail(t, topic)
			s.seen(t, time.Hour)
		}, url: func(t *testing.T, s *stand) string { return s.behind(t) }},
		{name: "the listener's note", want: place(7, native.StartSourceNote), set: func(t *testing.T, s *stand) {
			s.note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
		}},
		{name: "a note that is too old", want: lost(native.FloorUnknownExpired), set: func(t *testing.T, s *stand) {
			s.note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-one", Since: time.Now().Add(-contracts.DeliveryDuplicateWindow)})
		}},
		{name: "a note of another log", want: lost(native.FloorUnknownStreamReplaced), set: func(t *testing.T, s *stand) {
			s.note(t, bus.SessionResumeRecord{Floor: 7, StreamID: "log-zero"})
		}},
		{name: "neither consumer nor note", want: lost(native.FloorUnknownConsumerMissing), set: func(t *testing.T, s *stand) { s.mail(t, other) }},
		{name: "a list in pieces", want: sessionmove.OldState{Log: "log-one", First: 1, Lost: native.FloorUnknownConsumerMissing, Topics: long}, set: func(t *testing.T, s *stand) {
			s.mail(t, other)
			s.putInPieces(t, bus.InterestBucket, list(long...))
		}},
		{name: "a piece of the list is missing", want: lost(native.FloorUnknownConsumerMissing), list: kvchunk.ErrDamaged, set: func(t *testing.T, s *stand) {
			s.mail(t, other)
			pieces := s.putInPieces(t, bus.InterestBucket, list(long...))
			if err := s.bucket(t, bus.InterestBucket).Purge(pieces[1]); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no list", want: lost(native.FloorUnknownConsumerMissing), list: nats.ErrKeyNotFound, set: func(t *testing.T, s *stand) {
			s.mail(t, other)
			if err := s.bucket(t, bus.InterestBucket).Delete(moved); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a list of another session", want: lost(native.FloorUnknownConsumerMissing), list: store.ErrInterestUnbound, set: func(t *testing.T, s *stand) {
			s.mail(t, other)
			s.put(t, bus.InterestBucket, store.Interest{SessionID: "ses_other", MachineID: "machine", UpdatedAt: 1, Topics: []string{topic}})
		}},
		{name: "a lane with mail and one without", set: func(t *testing.T, s *stand) {
			s.mail(t, lane, lane)
			s.put(t, bus.InterestBucket, list(lane, laneOf("empty")))
		}, want: sessionmove.OldState{Log: "log-one", First: 1, Lost: native.FloorUnknownConsumerMissing, Topics: []string{lane, laneOf("empty")},
			Lanes: map[string]sessionmove.Lane{lane: {Held: 2}, laneOf("empty"): {}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := start(t, "", staleInfo)
			s.put(t, bus.InterestBucket, list(topic))
			tc.set(t, s)
			url := s.url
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

// behind is the hub where the server of the session's consumer does not know of a message that waits.
func (s *stand) behind(t *testing.T) string {
	t.Helper()
	info := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + fixedName(t)
	_, err := s.admin.Subscribe(staleInfo, func(asked *nats.Msg) {
		answer, err := s.admin.RequestWithContext(testwait.Context(t), info, nil)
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
		err = s.admin.Flush()
	}
	if err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, s.url, info)
	relay.Misdirect(0, 1<<30, staleInfo)
	return relay.URL()
}

func TestAChangeOfTheConsumerIsNoPlaceAndNoEnd(t *testing.T) {
	t.Parallel()
	s := start(t, "")
	hub := open(t, s.url)
	gone := func(want bool, when string) {
		t.Helper()
		if got, err := hub.OldSide().Gone(testwait.Context(t), moved); err != nil || got != want {
			t.Errorf("%s the consumer is gone: %t, %v", when, got, err)
		}
	}
	gone(true, "without a record")
	record := consumernames.Record{Key: moved, Current: fixedName(t) + "-2", Op: &consumernames.Op{Kind: consumernames.OpDelete, ReservedAt: time.Now(), Old: fixedName(t) + "-2"}}
	s.put(t, consumernames.SessionBucket, record)
	gone(false, "while the listener deletes it")
	if state, err := hub.OldSide().Look(testwait.Context(t), moved); err != nil || !state.Changing {
		t.Errorf("the look gave %+v, %v", state, err)
	}
	record.Op = nil
	s.put(t, consumernames.SessionBucket, record)
	s.consumer(t, fixedName(t), 0, 0)
	gone(false, "with the one of the fixed name")
	if err := s.js.DeleteConsumer(bus.Stream, fixedName(t)); err != nil {
		t.Fatal(err)
	}
	gone(true, "after its delete")
}

func TestWhatTheLoginMayNotReadIsNoAnswer(t *testing.T) {
	t.Parallel()
	for bucket, of := range map[string]func(sessionmove.OldState) error{
		bus.InterestBucket:          func(state sessionmove.OldState) error { return state.ListErr },
		consumernames.SessionBucket: func(state sessionmove.OldState) error { return state.PlaceErr },
	} {
		s := start(t, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
		if state, err := open(t, s.url).OldSide().Look(testwait.Context(t), moved); err != nil || !errors.Is(of(state), sessionmove.ErrDenied) {
			t.Errorf("without the read of %s the look gave %+v, %v", bucket, state, err)
		}
	}
	s := start(t, "$JS.API.STREAM.INFO."+bus.Stream)
	if _, err := open(t, s.url).OldSide().Look(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrDenied) {
		t.Errorf("without the log's info the look gave %v", err)
	}
}

func TestALaneThatNobodyCanCountHasAnError(t *testing.T) {
	t.Parallel()
	s := start(t, "")
	s.put(t, bus.InterestBucket, store.Interest{SessionID: moved, MachineID: "machine", UpdatedAt: 1, Topics: []string{lane}})
	relay := testnats.StartUnansweredSubjectInfoRelayOn(t, s.url, bus.Stream, lane)
	relay.Arm(1 << 30)
	state, err := open(t, relay.URL()).OldSide().Look(testwait.Context(t), moved)
	if err != nil || state.Lanes[lane].Err == nil {
		t.Errorf("the look gave %+v, %v", state, err)
	}
}
