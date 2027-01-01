package live_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/fnv"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

var (
	drawn  = strings.Repeat("3", 32)
	before = strings.Repeat("1", 32)
	nowLog = "log-one." + drawn
	hasher = notStored{}
)

type notStored struct{}

type lookSum struct{ hash.Hash64 }

func (s lookSum) Add(message sessionmove.LogMessage) {
	_, _ = fmt.Fprintln(s, message.Seq, message.StoredAt.UnixMilli())
}

func (s lookSum) String() string { return fmt.Sprintf("%016x", s.Sum64()) }

func (notStored) NewLookSum() sessionmove.LookSum { return lookSum{fnv.New64a()} }

func (notStored) MoveEnd(context.Context, string, sessionmove.MoveEndRequest) (sessionmove.MoveEndResult, error) {
	return sessionmove.MoveEndResult{}, errors.ErrUnsupported
}

func (notStored) LostOf(stores.Session) uint64 { return 0 }

type newStores struct {
	*livetest.Hub
	t   testing.TB
	log string
}

func withFanout(t testing.TB, s *livetest.Hub) newStores {
	t.Helper()
	s.Fanout(t)
	return newStores{s, t, "log-one"}
}

func (s newStores) put(bucket, key string, body []byte, err error) time.Time {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
	ack, err := s.JS.Publish("$KV."+bucket+"."+key, body)
	if err != nil {
		s.t.Fatal(err)
	}
	stored, err := s.JS.GetMsg("KV_"+bucket, ack.Sequence)
	if err != nil {
		s.t.Fatal(err)
	}
	return stored.Time
}

func (s newStores) fanout(key string, keyErr error, value interface{ Encode() ([]byte, error) }) time.Time {
	s.t.Helper()
	body, err := value.Encode()
	return s.put(native.FanoutBucket, key, body, cmp.Or(keyErr, err))
}

func (s newStores) draws(before string, through uint64) time.Time {
	s.t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	return s.fanout(key, err, native.FanoutLoss{Value: drawn, Before: before, Through: through, At: 1, StreamID: s.log})
}

func (s newStores) states(count uint64, after uint64, list listentry.List) uint64 {
	s.t.Helper()
	list.ContextID, list.ListID, list.Scope, list.TakenOff = strings.Repeat("c", 64), "list-a", json.RawMessage("{}"), map[string][]string{}
	entry := listentry.Entry{Write: fmt.Sprintf("%032x", count), Count: count, Before: after, List: list}
	if after > 0 {
		entry.WriteBefore = fmt.Sprintf("%032x", count-1)
	}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		s.t.Fatal(err)
	}
	ack, err := s.JS.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + s.ID, Header: header, Data: body})
	if err != nil {
		s.t.Fatal(err)
	}
	return ack.Sequence
}

func equal(t *testing.T, what string, got, want any, err error) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %+v, %v\nwant %+v", what, got, err, want)
	}
}

func TestTheNewSideGivesWhatItsStoresHold(t *testing.T) {
	t.Parallel()
	t.Run("the log and its name", func(t *testing.T) {
		t.Parallel()
		s := withFanout(t, livetest.Start(t, ""))
		s.Mail(t, topic)
		side := open(t, s.URL).NewSide(notStored{})
		log, err := side.Log(testwait.Context(t))
		if err != nil || log.ID != "log-one" || log.First != 1 || log.Unread == nil {
			t.Errorf("before fan-out drew a value the log is %+v, %v", log, err)
		}
		since := s.draws(before, 7)
		log, err = side.Log(testwait.Context(t))
		equal(t, "the log", log, sessionmove.LogState{ID: nowLog, Before: "log-one." + before, Through: 7, Since: since, First: 1}, err)
	})
	t.Run("each entry of the session's list", func(t *testing.T) {
		t.Parallel()
		s := withFanout(t, livetest.Start(t, ""))
		s.draws(before, 7)
		side := open(t, s.URL).NewSide(notStored{})
		entries, err := side.Entries(testwait.Context(t), moved)
		equal(t, "no list", entries, sessionmove.ListEntries{LogID: nowLog}, err)
		first := s.states(1, 0, listentry.List{Topics: []string{topic}})
		s.Mail(t, topic, topic)
		second := s.states(2, first, listentry.List{Handover: &listentry.HandoverTo{To: "ses_next", OfList: first}})
		entries, err = side.Entries(testwait.Context(t), moved)
		if err != nil || len(entries.Each) != 2 {
			t.Fatalf("got %+v, %v", entries, err)
		}
		if list, over := entries.Each[0], entries.Each[1]; list.Seq != first || list.Kind() != listentry.OwnList || over.Seq != second || over.Kind() != listentry.Handover || over.List.Handover.To != "ses_next" {
			t.Errorf("the entries are %+v", entries.Each)
		}
	})
	t.Run("how far fan-out has read", func(t *testing.T) {
		t.Parallel()
		s := withFanout(t, livetest.Start(t, ""))
		side := open(t, s.URL).NewSide(notStored{})
		at, sum := time.Date(2027, 1, 1, 10, 0, 0, 17, time.UTC), strings.Repeat("a", 16)
		want := sessionmove.Places{Own: topology.FanoutSliceOf(moved)}
		for slice := range native.FanoutSlices {
			if slice == native.FanoutSlices-1 {
				if places, err := side.Places(testwait.Context(t), moved); err == nil {
					t.Errorf("without the place of the last slice the read gave %+v", places)
				}
			}
			place := native.FanoutPlace{LogID: nowLog, LogSeq: 9, LogAt: at.UnixNano(), MailboxID: "box-one.a1", Began: &native.FanoutBegan{LogID: nowLog}}
			read := sessionmove.SlicePlace{LogID: nowLog, Seq: 9, At: at, LookSeq: 9, LookAt: at, LookSum: hasher.NewLookSum().String()}
			if slice == 3 {
				place.LookSum, read.LookSum, read.LookAt = sum, sum, time.Time{}
				place.LookSeq, read.LookSeq = 4, 4
			}
			key, err := native.FanoutPlaceKey(slice)
			read.StoredAt = s.fanout(key, err, place)
			want.Each = append(want.Each, read)
		}
		places, err := side.Places(testwait.Context(t), moved)
		equal(t, "the places", places, want, err)
	})
	t.Run("the session's copies, and how far it has finished them", func(t *testing.T) {
		t.Parallel()
		s := withFanout(t, livetest.StartThree(t))
		s.SessionRecords(t)
		side, slice := open(t, s.URL).NewSide(notStored{}), topology.FanoutSliceOf(moved)
		mark, err := side.Mark(testwait.Context(t), moved)
		equal(t, "no mark", mark, (*sessionmove.Mark)(nil), err)
		newest, err := side.Newest(testwait.Context(t), moved)
		equal(t, "no copy", newest, (*sessionmove.NewestCopy)(nil), err)
		record, err := side.Session(testwait.Context(t), moved)
		equal(t, "no record", record, (*sessionmove.SessionRecord)(nil), err)

		owes := time.UnixMilli(1_798_800_000_123).UTC()
		key, err := native.FanoutBehindKey(slice, moved)
		s.fanout(key, err, native.FanoutBehind{
			LogID: nowLog, LogSeq: 6, List: json.RawMessage("{}"), ListLogSeq: 2, ListLogID: nowLog, ListWriteID: strings.Repeat("2", 32),
			Change: 1, Reason: native.FanoutBehindMailboxRefuses, OwesSince: uint64(owes.UnixMilli()),
		})
		key, err = native.FanoutRowKey(slice, moved)
		s.fanout(key, err, native.FanoutRow{Copy: 3, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: nowLog, LogSeq: 5, LogTime: 1, Change: 1})
		body, err := stores.EncodeSession(stores.Session{
			MailboxID: "box-one.a1", LogID: nowLog, RecordsID: "the-one", FanoutID: "the-one",
			Place: stores.CopyPosition{Seq: 2, LogSeq: 4},
		})
		s.put(topology.SessionRecordsBucket, "session."+moved, body, err)

		mark, err = side.Mark(testwait.Context(t), moved)
		equal(t, "the mark", mark, &sessionmove.Mark{LogID: nowLog, Seq: 6, Stay: 1, OwesSince: owes}, err)
		newest, err = side.Newest(testwait.Context(t), moved)
		equal(t, "the newest copy", newest, &sessionmove.NewestCopy{MailboxID: "box-one.a1", Copy: 3, LogID: nowLog, Stay: 1}, err)
		want := sessionmove.SessionRecord{MailboxID: "box-one.a1", Place: 2, LogID: nowLog, LogSeq: 4, ReplacedNone: true}
		record, err = side.Session(testwait.Context(t), moved)
		equal(t, "the record", record, &want, err)

		body, err = stores.EncodeReplaced(stores.Replaced{Sessions: []stores.ReplacedName{{Session: "ses_old", Since: 1}}})
		s.put(topology.SessionRecordsBucket, "replaced."+moved, body, err)
		want.ReplacedNone = false
		record, err = side.Session(testwait.Context(t), moved)
		equal(t, "the record of a session that replaced one", record, &want, err)
	})
	t.Run("the next message, and the subagents that got one", func(t *testing.T) {
		t.Parallel()
		s := withFanout(t, livetest.Start(t, ""))
		side := open(t, s.URL).NewSide(notStored{})
		of := func(session, child string) string {
			return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(session)) + "~" + child
		}
		s.Mail(t, contracts.AgentSubject("APP", of(moved, "early")), topic, contracts.LegacyAgentSubject(of(moved, "b")), contracts.AgentSubject("APP", of(moved, "b")),
			contracts.AgentSubject("APP", of(moved, "a")), contracts.AgentSubject("APP", of("ses_other", "c")), contracts.AgentSubject("APP", moved))
		names, err := side.Subagents(testwait.Context(t), moved, 2)
		equal(t, "the subagents", names, []string{of(moved, "a"), of(moved, "b")}, err)
		if err := s.JS.DeleteMsg(bus.Stream, 2); err != nil {
			t.Fatal(err)
		}
		if next, err := side.NextMessage(testwait.Context(t), 1); err != nil || next == nil || next.Seq != 3 || next.StoredAt.IsZero() {
			t.Errorf("after message 1 comes %+v, %v", next, err)
		}
		next, err := side.NextMessage(testwait.Context(t), 7)
		equal(t, "the end of the log", next, (*sessionmove.LogMessage)(nil), err)
	})
}

func TestTheNewSideSaysWhatTheToolMayNotRead(t *testing.T) {
	t.Parallel()
	s := withFanout(t, livetest.Start(t, "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket))
	s.draws(before, 7)
	if log, err := open(t, s.URL).NewSide(notStored{}).Log(testwait.Context(t)); !errors.Is(err, sessionmove.ErrDenied) {
		t.Errorf("the read gave %+v, %v, want %v", log, err, sessionmove.ErrDenied)
	}
}
