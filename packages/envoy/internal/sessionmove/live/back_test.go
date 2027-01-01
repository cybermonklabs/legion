package live_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

type hurried struct{ clock.Clock }

func (h hurried) Sleep(ctx context.Context, d time.Duration) error {
	return h.Clock.Sleep(ctx, min(d, 50*time.Millisecond))
}

type readService struct {
	newStores
	list  uint64
	atEnd func()
}

func (r *readService) MoveEnd(_ context.Context, _ string, request sessionmove.MoveEndRequest) (sessionmove.MoveEndResult, error) {
	left := &sessionmove.MoveEndLeft{Known: true, Messages: 1, OldestAt: time.Now().UnixMilli(), Sessions: []string{}, Senders: []string{}}
	if request.CountOnly {
		return sessionmove.MoveEndResult{Status: sessionmove.MoveEndCounted, Left: left}, nil
	}
	r.atEnd()
	cameBy := uint64(1)
	end := r.states(2, r.list, listentry.List{Topics: []string{r.Follows}, Ended: "move", CameBy: &cameBy, LeftBy: &request.Move})
	return sessionmove.MoveEndResult{Status: sessionmove.MoveEndEnded, End: &sessionmove.LogPosition{LogID: r.log + "." + drawn, LogSeq: end}, Left: left}, nil
}

func (s newStores) servesSince(list, finished, unread uint64) {
	s.t.Helper()
	name, slice := s.log+"."+drawn, topology.FanoutSliceOf(s.ID)
	storedAt := func(seq uint64) time.Time {
		message, err := s.JS.GetMsg(bus.Stream, seq)
		if err != nil {
			s.t.Fatal(err)
		}
		return message.Time
	}
	sum := signkey.Sum(0).With(unread, storedAt(unread).UnixNano())
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		s.fanout(key, err, native.FanoutPlace{
			LogID: name, LogSeq: unread, LogAt: storedAt(unread).UnixNano(), LookSeq: finished, LookAt: storedAt(finished).UnixNano(), LookSum: sum.String(),
			MailboxID: "box-one.a1", Began: &native.FanoutBegan{LogID: name},
		})
	}
	key, err := native.FanoutRowKey(slice, s.ID)
	s.fanout(key, err, native.FanoutRow{
		Copy: 2, StoredAt: 1, MailboxID: "box-one.a1", MessageID: strings.Repeat("b", 64), LogID: name, LogSeq: unread, LogTime: storedAt(unread).UnixNano(), Change: 1, Steps: []uint64{1},
	})
	body, err := stores.EncodeSession(stores.Session{
		MailboxID: "box-one.a1", LogID: name, RecordsID: "the-one", FanoutID: "the-one", Place: stores.CopyPosition{Seq: 1, LogSeq: finished},
	})
	s.put(topology.SessionRecordsBucket, "session."+s.ID, body, err)
}

func (m *mover) hurries(t *testing.T, to native.Side, service *readService) <-chan sessionmove.Result {
	t.Helper()
	token := natscred.ServiceFile(m.token, "--token-file")
	signIn, err := live.NewSignIn(m.signIn, token)
	if err != nil {
		t.Fatal(err)
	}
	hub, ended := open(t, m.servers), make(chan sessionmove.Result, 1)
	go func() {
		ended <- sessionmove.Mover{
			Records: hub.Records(), OldSide: hub.OldSide(), NewSide: hub.NewSide(service), SignIn: signIn, Clock: hurried{clock.Real()}, NewID: id.New, Progress: io.Discard,
		}.Run(testwait.Context(t), sessionmove.Command{Session: m.ID, To: to})
	}()
	return ended
}

func (m *mover) goesOver(t *testing.T) {
	t.Helper()
	ended := m.hurries(t, native.SideNative, nil)
	m.awaitPermission(t)
	m.hasTheListenerAsk(t)
	if result := testwait.Receive(t, "the end of the move to native", ended); result.Code != sessionmove.ExitDone {
		t.Fatalf("the move to native ended with %d and\n%s", result.Code, result.Text)
	}
}

func (m *mover) hearsNext(t *testing.T, want, never string) {
	t.Helper()
	for {
		switch got := string(m.client.Next(t).Msg.Data); {
		case strings.Contains(got, want):
			return
		case strings.Contains(got, never):
			t.Fatalf("the session got %q, which it had finished on native", never)
		}
	}
}

func TestASessionGoesOverAndBack(t *testing.T) {
	t.Parallel()
	_, s := standOnThreeServers(t)
	m := s.mover(t, "goes over and back")
	m.isServed(t, listenertest.Done, m.Follows)
	m.awaitConfirmed(t, m.mail(t, m.Follows, "before the move"))
	m.hears(t, "before the move")
	m.goesOver(t)

	onNative := withFanout(t, m.Hub)
	onNative.log = s.log
	onNative.SessionRecords(t)
	onNative.draws("", 0)
	log, err := m.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	log.Config.Subjects = append(log.Config.Subjects, native.SessionListPrefix+"*")
	if _, err := m.JS.UpdateStream(&log.Config); err != nil {
		t.Fatal(err)
	}
	cameBy := uint64(1)
	list := onNative.states(1, 0, listentry.List{Topics: []string{m.Follows}, CameBy: &cameBy})
	finished, unread := m.mail(t, m.Follows, "finished on native"), m.mail(t, m.Follows, "unread on native")
	onNative.servesSince(list, finished, unread)

	heard := m.client.Frames()
	ended := m.hurries(t, native.SideLegacy, &readService{newStores: onNative, list: list, atEnd: func() {
		m.mail(t, m.Follows, "while the move is open")
		m.hasTheListenerAsk(t)
		if now := m.client.Frames(); now != heard {
			t.Errorf("the old side delivered %d messages before the record closed", now-heard)
		}
	}})
	testwait.Until(t, "the move back to close", func() (native.Transfer, bool) {
		record, _ := m.record(t)
		return record, record.State == native.TransferClosed && record.Change.Side == native.SideLegacy
	})
	testwait.Until(t, "the listener to serve the session again", func() (string, bool) {
		answer := m.registers(t, m.Follows)
		return answer.body, answer.status == http.StatusOK
	})
	m.hearsNext(t, "unread on native", "finished on native")
	m.hearsNext(t, "while the move is open", "finished on native")
	result := testwait.Receive(t, "the end of the command", ended)
	record, _ := m.record(t)
	if start := record.Change.Start; result.Code != sessionmove.ExitDone || record.Change.Place != 2 || start.Seq != finished || start.Source != native.StartSourceNewSide || len(start.Lost) > 0 || start.Back.Places != nil {
		t.Fatalf("the move back ended with %d and\n%s\nthe start %+v, want it at message %d", result.Code, result.Text, start, finished)
	}

	last := m.mail(t, m.Follows, "on legacy again")
	m.awaitConfirmed(t, last)
	m.goesOver(t)
	if record, _ := m.record(t); record.Change.Place != 3 || record.Change.Start.Seq < last || record.Change.Start.Reason != "" {
		t.Errorf("the second move to native starts at %+v, want it at message %d or later", record.Change.Start, last)
	}
}
