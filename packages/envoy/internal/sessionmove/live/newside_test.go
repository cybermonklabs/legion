package live_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/topology"
)

var (
	before = strings.Repeat("1", 32)
	nowLog = "log-one." + livetest.Drawn
)

func newSideAt(t *testing.T, log, newServers string) sessionmove.NewSide {
	t.Helper()
	hub := open(t, log)
	if newServers == log {
		return hub.NewSide(hub)
	}
	return hub.NewSide(open(t, newServers))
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
		s := livetest.Start(t, "").NewSide(t, "log-one")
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
		since := s.Draws(before, 7)
		log, err = side.Log(testwait.Context(t))
		equal(t, "the log", log, sessionmove.LogState{ID: nowLog, Before: "log-one." + before, Through: 7, Since: since, First: 1, FirstAt: oldest.Time}, err)
	})
	t.Run("each entry of the session's list", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "").NewSide(t, "log-one")
		s.Draws(before, 7)
		side := newSideAt(t, s.URL, s.URL)
		entries, err := side.Entries(testwait.Context(t), moved)
		equal(t, "no list", entries, sessionmove.ListEntries{LogID: nowLog}, err)
		last, err := side.LastEntry(testwait.Context(t), moved)
		equal(t, "no last entry", last, (*sessionmove.ListEntry)(nil), err)
		sessions, err := side.Sessions(testwait.Context(t))
		equal(t, "the sessions without a list", sessions, []string(nil), err)
		first := s.States(1, 0, listentry.List{Topics: []string{topic}})
		s.Mail(t, topic, topic)
		second := s.States(2, first, listentry.List{Handover: &listentry.HandoverTo{To: "ses_next", OfList: first}})
		entries, err = side.Entries(testwait.Context(t), moved)
		if err != nil || len(entries.Each) != 2 {
			t.Fatalf("got %+v, %v", entries, err)
		}
		if list, over := entries.Each[0], entries.Each[1]; list.Seq != first || list.Kind() != listentry.OwnList || over.Seq != second || over.Kind() != listentry.Handover || over.List.Handover.To != "ses_next" {
			t.Errorf("the entries are %+v", entries.Each)
		}
		last, err = side.LastEntry(testwait.Context(t), moved)
		equal(t, "the last entry", last, &entries.Each[1], err)
		sessions, err = side.Sessions(testwait.Context(t))
		equal(t, "the sessions with a list", sessions, []string{moved}, err)
		if _, err := s.JS.Publish(native.SessionListPrefix+moved, []byte("no list")); err != nil {
			t.Fatal(err)
		}
		if entries, err = side.Entries(testwait.Context(t), moved); !errors.Is(err, sessionmove.ErrBadList) {
			t.Errorf("an entry that is no list gave %+v, %v", entries, err)
		}
		if last, err = side.LastEntry(testwait.Context(t), moved); last != nil || !errors.Is(err, sessionmove.ErrBadList) {
			t.Errorf("a last entry that is no list gave %+v, %v", last, err)
		}
		const broken = "ses_broken_header"
		testnats.PublishHeaderBlock(t, s.URL, "", native.SessionListPrefix+broken, []byte(brokenHeader), []byte("{}"))
		testwait.Until(t, "the store to hold the entry", func() (struct{}, bool) {
			entries, err = side.Entries(testwait.Context(t), broken)
			return struct{}{}, err != nil
		})
		if !errors.Is(err, sessionmove.ErrBadList) {
			t.Errorf("an entry with a broken header gave %+v, %v", entries, err)
		}
		if last, err = side.LastEntry(testwait.Context(t), broken); last != nil || !errors.Is(err, sessionmove.ErrBadList) {
			t.Errorf("a last entry with a broken header gave %+v, %v", last, err)
		}
	})
	t.Run("how far fan-out has read", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "").NewSide(t, "log-one")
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
			read.StoredAt = s.Keeps(key, err, place)
			want.Each = append(want.Each, read)
		}
		places, err := side.Places(testwait.Context(t), moved)
		equal(t, "the places", places, want, err)
	})
	t.Run("the session's copies, and how far it has finished them", func(t *testing.T) {
		t.Parallel()
		s := livetest.StartThree(t).NewSide(t, "log-one")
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
		s.Keeps(key, err, native.FanoutBehind{
			LogID: nowLog, LogSeq: 6, List: json.RawMessage("{}"), ListLogSeq: 2, ListLogID: nowLog, ListWriteID: strings.Repeat("2", 32),
			Change: 1, Reason: native.FanoutBehindMailboxRefuses, OwesSince: uint64(owes.UnixMilli()),
		})
		key, err = native.FanoutRowKey(slice, moved)
		s.Keeps(key, err, native.FanoutRow{Copy: 3, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: nowLog, LogSeq: 5, LogTime: 1, Change: 1})
		body, err := stores.EncodeSession(stores.Session{
			MailboxID: "box-one.a1", LogID: nowLog, RecordsID: "the-one", FanoutID: "the-one",
			Place: stores.CopyPosition{Seq: 2, LogSeq: 4}, MoveLost: 1, PlaceSetFor: 2,
		})
		s.Puts(topology.SessionRecordsBucket, "session."+moved, body, err)

		mark, err = side.Mark(testwait.Context(t), moved)
		equal(t, "the mark", mark, &sessionmove.Mark{LogID: nowLog, Seq: 6, Stay: 1, OwesSince: owes}, err)
		newest, err = side.Newest(testwait.Context(t), moved)
		equal(t, "the newest copy", newest, &sessionmove.NewestCopy{MailboxID: "box-one.a1", Copy: 3, LogID: nowLog, Stay: 1}, err)
		want := sessionmove.SessionRecord{MailboxID: "box-one.a1", Place: 2, LogID: nowLog, LogSeq: 4, LostOf: 1, SetFor: 2, ReplacedNone: true}
		record, err = side.Session(testwait.Context(t), moved)
		equal(t, "the record", record, &want, err)

		body, err = stores.EncodeReplaced(stores.Replaced{Sessions: []stores.ReplacedName{{Session: "ses_old", Since: 1}}})
		s.Puts(topology.SessionRecordsBucket, "replaced."+moved, body, err)
		want.ReplacedNone = false
		record, err = side.Session(testwait.Context(t), moved)
		equal(t, "the record of a session that replaced one", record, &want, err)
	})
	t.Run("the next message, and the subagents that got one", func(t *testing.T) {
		t.Parallel()
		s := livetest.Start(t, "").NewSide(t, "log-one")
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
}

func TestTheNewSideReadsTheLogAndTheStoresEachOnItsOwnServers(t *testing.T) {
	t.Parallel()
	today, newServers := livetest.Start(t, ""), livetest.StartThree(t)
	stores := newServers.NewSide(t, "log-one")
	stores.SessionRecords(t)
	stores.Draws(before, 7)
	today.Mail(t, topic, topic)
	entry := livetest.NewSide{Hub: today, T: t, LogID: "log-one"}.States(1, 0, listentry.List{Topics: []string{topic}})
	slice := topology.FanoutSliceOf(moved)
	key, err := native.FanoutRowKey(slice, moved)
	stores.Keeps(key, err, native.FanoutRow{Copy: 3, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: nowLog, LogSeq: 2, LogTime: 1, Change: 1})
	livetest.AnswersMoveEnd(t, newServers.Admin, func(native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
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
	s.NewSide(t, "log-one").SessionRecords(t)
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

func TestTheNewSideSaysWhyTheReadServiceEndedNoList(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "")
	side, request := newSideAt(t, s.URL, s.URL), native.MoveEndRequest{RequestID: id.New(), CountOnly: true}
	if result, err := side.MoveEnd(testwait.Context(t), moved, request); !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("with no read service the answer was %+v, %v; want %v", result, err, nats.ErrNoResponders)
	}
	livetest.AnswersMoveEnd(t, s.Admin, func(native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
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
	s := livetest.Start(t, "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket).NewSide(t, "log-one")
	s.Draws(before, 7)
	log, err := newSideAt(t, s.URL, s.URL).Log(testwait.Context(t))
	if err != nil || log.ID != s.LogID || !errors.Is(log.Unread, sessionmove.ErrDenied) {
		t.Errorf("the read gave %+v, %v, want the log alone and %v for the stores", log, err, sessionmove.ErrDenied)
	}
}
