package live_test

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

var (
	drawn  = strings.Repeat("3", 32)
	before = strings.Repeat("1", 32)
	nowLog = "log-one." + drawn
)

func newSideAt(t *testing.T, log, newServers string) sessionmove.NewSide {
	t.Helper()
	hub := open(t, log)
	if newServers == log {
		return hub.NewSide(hub)
	}
	return hub.NewSide(open(t, newServers))
}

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
		oldest, err := s.JS.GetMsg(bus.Stream, 1)
		if err != nil {
			t.Fatal(err)
		}
		side := newSideAt(t, s.URL, s.URL)
		log, err := side.Log(testwait.Context(t))
		if err != nil || log.ID != "log-one" || log.First != 1 || !log.FirstAt.Equal(oldest.Time) || log.Unread == nil {
			t.Errorf("before fan-out drew a value the log is %+v, %v", log, err)
		}
		since := s.draws(before, 7)
		log, err = side.Log(testwait.Context(t))
		equal(t, "the log", log, sessionmove.LogState{ID: nowLog, Before: "log-one." + before, Through: 7, Since: since, First: 1, FirstAt: oldest.Time}, err)
	})
	t.Run("each entry of the session's list", func(t *testing.T) {
		t.Parallel()
		s := withFanout(t, livetest.Start(t, ""))
		s.draws(before, 7)
		side := newSideAt(t, s.URL, s.URL)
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
		side := newSideAt(t, s.URL, s.URL)
		at, sum := time.Date(2027, 1, 1, 10, 0, 0, 17, time.UTC), strings.Repeat("a", 16)
		want := sessionmove.Places{Own: topology.FanoutSliceOf(moved)}
		for slice := range native.FanoutSlices {
			if slice == native.FanoutSlices-1 {
				if places, err := side.Places(testwait.Context(t), moved); err == nil {
					t.Errorf("without the place of the last slice the read gave %+v", places)
				}
			}
			place := native.FanoutPlace{LogID: nowLog, LogSeq: 9, LogAt: at.UnixNano(), MailboxID: "box-one.a1", Began: &native.FanoutBegan{LogID: nowLog}}
			read := sessionmove.SlicePlace{LogID: nowLog, Seq: 9, At: at, LookSeq: 9, LookAt: at, LookSum: signkey.Sum(0).String()}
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
		side, slice := newSideAt(t, s.URL, s.URL), topology.FanoutSliceOf(moved)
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
			Place: stores.CopyPosition{Seq: 2, LogSeq: 4}, MoveLost: 1,
		})
		s.put(topology.SessionRecordsBucket, "session."+moved, body, err)

		mark, err = side.Mark(testwait.Context(t), moved)
		equal(t, "the mark", mark, &sessionmove.Mark{LogID: nowLog, Seq: 6, Stay: 1, OwesSince: owes}, err)
		key, err = native.FanoutBehindKey(slice, moved)
		marked := s.fanout(key, err, native.FanoutBehind{
			LogID: nowLog, LogSeq: 6, List: json.RawMessage("{}"), ListLogSeq: 2, ListLogID: nowLog, ListWriteID: strings.Repeat("2", 32),
			Reason: native.FanoutBehindMailWaited, NewSession: &native.FanoutNewSession{LogFirst: 1},
		})
		mark, err = side.Mark(testwait.Context(t), moved)
		equal(t, "the mark of a new session", mark, &sessionmove.Mark{LogID: nowLog, Seq: 6, NewSessionAt: marked}, err)
		newest, err = side.Newest(testwait.Context(t), moved)
		equal(t, "the newest copy", newest, &sessionmove.NewestCopy{MailboxID: "box-one.a1", Copy: 3, LogID: nowLog, Stay: 1}, err)
		want := sessionmove.SessionRecord{MailboxID: "box-one.a1", Place: 2, LogID: nowLog, LogSeq: 4, LostOf: 1, ReplacedNone: true}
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
		side := newSideAt(t, s.URL, s.URL)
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
	t.Run("the next message to the session itself", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "")
		side := newSideAt(t, s.URL, s.URL)
		s.Mail(t, contracts.AgentSubject("APP", moved), topic, native.NoticePrefix+"APP."+moved, contracts.AgentSubject("APP", "ses_other"), contracts.LegacyAgentSubject(moved), contracts.AgentSubject("OPS", moved))
		for after, want := range map[uint64]uint64{0: 1, 1: 3, 3: 5, 5: 6, 6: 0} {
			next, err := side.NextDirect(testwait.Context(t), moved, after)
			if err != nil || (next == nil) != (want == 0) || next != nil && (next.Seq != want || next.StoredAt.IsZero()) {
				t.Errorf("after message %d comes %+v, %v, want %d", after, next, err, want)
			}
		}
	})
}

func TestTheNewSideReadsTheLogAndTheStoresEachOnItsOwnServers(t *testing.T) {
	t.Parallel()
	today, newServers := livetest.Start(t, ""), livetest.StartThree(t)
	stores := withFanout(t, newServers)
	stores.SessionRecords(t)
	stores.draws(before, 7)
	today.Mail(t, topic, topic)
	entry := newStores{today, t, "log-one"}.states(1, 0, listentry.List{Topics: []string{topic}})
	slice := topology.FanoutSliceOf(moved)
	key, err := native.FanoutRowKey(slice, moved)
	stores.fanout(key, err, native.FanoutRow{Copy: 3, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: nowLog, LogSeq: 2, LogTime: 1, Change: 1})
	answers(t, newServers.Admin, func(native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
		return native.MoveEndResult{Status: native.MoveEndStatusLaterStay}, nil
	})

	side := newSideAt(t, today.URL, newServers.URL)
	entries, err := side.Entries(testwait.Context(t), moved)
	if err != nil || entries.LogID != nowLog || len(entries.Each) != 1 || entries.Each[0].Seq != entry {
		t.Errorf("the session's list is %+v, %v; want entry %d of today's servers under %s, which fan-out's store names", entries, err, entry, nowLog)
	}
	newest, err := side.Newest(testwait.Context(t), moved)
	equal(t, "the newest copy", newest, &sessionmove.NewestCopy{MailboxID: "box-one.a1", Copy: 3, LogID: nowLog, Stay: 1}, err)
	result, err := side.MoveEnd(testwait.Context(t), moved, native.MoveEndRequest{RequestID: id.New(), Move: 2})
	equal(t, "the read service's answer", result, native.MoveEndResult{Status: native.MoveEndStatusLaterStay}, err)
}

func TestTheNewSideIsReadOnceItsServersCome(t *testing.T) {
	t.Parallel()
	s := livetest.StartThree(t)
	withFanout(t, s).SessionRecords(t)
	first, _, _ := strings.Cut(s.URL, ",")
	way := testnats.StartProxy(t, first)
	way.Cut()
	side := open(t, s.URL).NewSide(opened(t, way.URL(), live.OpenNewServers))
	if _, err := side.Session(testwait.Context(t), moved); err == nil || !strings.Contains(err.Error(), "connect to the native path's servers: ") {
		t.Errorf("while its servers are away, the session's record is read with %v; want why nobody reached them", err)
	}
	way.Restore()
	testwait.Until(t, "the session's record is read once the servers are there", func() (error, bool) {
		_, err := side.Session(testwait.Context(t), moved)
		return err, err == nil
	})
}

func answers(t testing.TB, conn *nats.Conn, answer func(native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal)) {
	t.Helper()
	if _, err := conn.Subscribe(native.CatchupMoveEndPrefix+"*", func(msg *nats.Msg) {
		request, err := native.DecodeMoveEndRequest(msg.Data)
		if err != nil || !strings.HasPrefix(msg.Reply, natsgrant.CatchupSessionMoveInbox+".") {
			t.Errorf("the request %s asks for its answer on %s: %v", msg.Data, msg.Reply, err)
			return
		}
		said := native.SessionCallAnswer[native.MoveEndResult]{RequestID: request.RequestID}
		if result, refusal := answer(request); refusal != nil {
			said.Refusal = refusal
		} else {
			said.Result = &result
		}
		body, err := native.EncodeMoveEndAnswer(said)
		if err == nil {
			err = msg.Respond(body)
		}
		if err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestTheNewSideSaysWhyTheReadServiceEndedNoList(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "")
	side, request := newSideAt(t, s.URL, s.URL), native.MoveEndRequest{RequestID: id.New(), CountOnly: true}
	if result, err := side.MoveEnd(testwait.Context(t), moved, request); !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("with no read service the answer was %+v, %v; want %v", result, err, nats.ErrNoResponders)
	}
	answers(t, s.Admin, func(native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
		return native.MoveEndResult{}, &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1500}
	})
	result, err := side.MoveEnd(testwait.Context(t), moved, request)
	if want := (&sessionmove.MoveEndRefused{Code: native.SessionCallRefusalUnavailable, Again: 1500 * time.Millisecond}); !reflect.DeepEqual(err, error(want)) {
		t.Errorf("the answer was %+v, %v; want %+v", result, err, want)
	}

	denied := livetest.Start(t, native.CatchupMoveEndPrefix+"*")
	if result, err := newSideAt(t, denied.URL, denied.URL).MoveEnd(testwait.Context(t), moved, request); !errors.Is(err, sessionmove.ErrDenied) {
		t.Errorf("without the right to ask the answer was %+v, %v; want %v", result, err, sessionmove.ErrDenied)
	}
}

func TestTheNewSideSaysWhatTheToolMayNotRead(t *testing.T) {
	t.Parallel()
	s := withFanout(t, livetest.Start(t, "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket))
	s.draws(before, 7)
	log, err := newSideAt(t, s.URL, s.URL).Log(testwait.Context(t))
	if err != nil || log.ID != s.log || !errors.Is(log.Unread, sessionmove.ErrDenied) {
		t.Errorf("the read gave %+v, %v, want the log alone and %v for the stores", log, err, sessionmove.ErrDenied)
	}
}
