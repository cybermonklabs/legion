package livetest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Drawn is the value that fan-out has drawn for its log store, as Draws stores it.
const Drawn = "33333333333333333333333333333333"

// NewSide stands for the programs of the new path: it writes what they keep for the session of Hub. LogID is the
// identity of the log.
type NewSide struct {
	*Hub
	T     testing.TB
	LogID string
}

// NewSide serves fan-out's bucket, and is the new side of the session.
func (s *Hub) NewSide(t testing.TB, logID string) NewSide {
	t.Helper()
	s.Fanout(t)
	return NewSide{s, t, logID}
}

// LogName is the name that fan-out gives the log.
func (s NewSide) LogName() string { return s.LogID + "." + Drawn }

// Puts stores body, unless err is an error, and gives the time that the store has for it.
func (s NewSide) Puts(bucket, key string, body []byte, err error) time.Time {
	s.T.Helper()
	if err != nil {
		s.T.Fatal(err)
	}
	ack, err := s.JS.Publish("$KV."+bucket+"."+key, body)
	if err != nil {
		s.T.Fatal(err)
	}
	stored, err := s.JS.GetMsg("KV_"+bucket, ack.Sequence)
	if err != nil {
		s.T.Fatal(err)
	}
	return stored.Time
}

// Keeps stores value in fan-out's bucket, unless keyErr is an error, and gives the time that the store has for it.
func (s NewSide) Keeps(key string, keyErr error, value interface{ Encode() ([]byte, error) }) time.Time {
	s.T.Helper()
	body, err := value.Encode()
	return s.Puts(native.FanoutBucket, key, body, cmp.Or(keyErr, err))
}

// Draws stores that fan-out has drawn its value for the log after before, which named the log through the number.
func (s NewSide) Draws(before string, through uint64) time.Time {
	s.T.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	return s.Keeps(key, err, native.FanoutLoss{Value: Drawn, Before: before, Through: through, At: 1, StreamID: s.LogID})
}

// States puts list into the log as the session's entry of the number count, after the entry at the number after.
func (s NewSide) States(count, after uint64, list listentry.List) uint64 {
	s.T.Helper()
	list.ContextID, list.ListID, list.Scope, list.TakenOff = strings.Repeat("c", 64), "list-a", json.RawMessage("{}"), map[string][]string{}
	entry := listentry.Entry{Write: fmt.Sprintf("%032x", count), Count: count, Before: after, List: list}
	if after > 0 {
		entry.WriteBefore = fmt.Sprintf("%032x", count-1)
	}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		s.T.Fatal(err)
	}
	ack, err := s.JS.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + s.ID, Header: header, Data: body})
	if err != nil {
		s.T.Fatal(err)
	}
	return ack.Sequence
}

// ServesSince stores that the session has finished the message at the number finished since its entry at list, and that
// fan-out has read the log up to the message at unread, which the session has not finished.
func (s NewSide) ServesSince(list, finished, unread uint64) {
	s.T.Helper()
	name, slice := s.LogName(), topology.FanoutSliceOf(s.ID)
	storedAt := func(seq uint64) time.Time {
		message, err := s.JS.GetMsg(bus.Stream, seq)
		if err != nil {
			s.T.Fatal(err)
		}
		return message.Time
	}
	sum := signkey.Sum(0).With(unread, storedAt(unread).UnixNano())
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		s.Keeps(key, err, native.FanoutPlace{
			LogID: name, LogSeq: unread, LogAt: storedAt(unread).UnixNano(), LookSeq: finished, LookAt: storedAt(finished).UnixNano(), LookSum: sum.String(),
			MailboxID: "box-one.a1", Began: &native.FanoutBegan{LogID: name},
		})
	}
	key, err := native.FanoutRowKey(slice, s.ID)
	s.Keeps(key, err, native.FanoutRow{
		Copy: 2, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: name, LogSeq: unread, LogTime: storedAt(unread).UnixNano(), Change: 1, Steps: []uint64{1},
	})
	body, err := stores.EncodeSession(stores.Session{
		MailboxID: "box-one.a1", LogID: name, RecordsID: "the-one", FanoutID: "the-one", Place: stores.CopyPosition{Seq: 1, LogSeq: finished},
	})
	s.Puts(topology.SessionRecordsBucket, "session."+s.ID, body, err)
}

// EndsItsList answers a move back as the read service does: it ends the session's list, whose entry stands at list, after
// atEnd.
func (s NewSide) EndsItsList(list uint64, atEnd func()) {
	s.T.Helper()
	AnswersMoveEnd(s.T, s.Admin, func(request native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
		left := &native.MoveEndLeft{Known: true, Messages: 1, OldestAt: uint64(time.Now().UnixMilli()), Sessions: []string{}, Senders: []string{}}
		if request.CountOnly {
			return native.MoveEndResult{Status: native.MoveEndStatusCounted, Left: left}, nil
		}
		atEnd()
		cameBy := uint64(1)
		end := s.States(2, list, listentry.List{Topics: []string{s.Follows}, Ended: "move", CameBy: &cameBy, LeftBy: &request.Move})
		return native.MoveEndResult{Status: native.MoveEndStatusEnded, End: &native.LogPlace{LogID: s.LogName(), LogSeq: end}, Left: left}, nil
	})
}

// AnswersMoveEnd has answer serve the requests of a move back for the end of a list.
func AnswersMoveEnd(t testing.TB, conn *nats.Conn, answer func(native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal)) {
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
