package live_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/signkey"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type readService struct {
	newStores
	list  uint64
	atEnd func()
}

func (r *readService) ends(request native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
	left := &native.MoveEndLeft{Known: true, Messages: 1, OldestAt: uint64(time.Now().UnixMilli()), Sessions: []string{}, Senders: []string{}}
	if request.CountOnly {
		return native.MoveEndResult{Status: native.MoveEndStatusCounted, Left: left}, nil
	}
	r.atEnd()
	cameBy := uint64(1)
	end := r.states(2, r.list, listentry.List{Topics: []string{r.Follows}, Ended: "move", CameBy: &cameBy, LeftBy: &request.Move})
	return native.MoveEndResult{Status: native.MoveEndStatusEnded, End: &native.LogPlace{LogID: r.log + "." + drawn, LogSeq: end}, Left: left}, nil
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
	run := m.start(t)
	m.awaitPermission(t)
	m.hasTheListenerAsk(t)
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move to native ended with %d and\n%s\nstderr:\n%s", code, result, run.errout.String())
	}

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
	answers(t, m.Admin, (&readService{newStores: onNative, list: list, atEnd: func() {
		m.mail(t, m.Follows, "while the move is open")
		m.hasTheListenerAsk(t)
		if now := m.client.Frames(); now != heard {
			t.Errorf("the old side delivered %d messages before the record closed", now-heard)
		}
	}}).ends)
	m.killedAtWrite(t, func(_ int, record native.Transfer) bool { return record.Step == native.TransferStepEnd }, true, "--to", "legacy")
	run = m.start(t, "--to", "legacy")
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
	result, code := run.end(t)
	record, _ := m.record(t)
	if start := record.Change.Start; code != sessionmove.ExitDone || record.Change.Place != 2 || start.Seq != finished || start.Source != native.StartSourceNewSide || len(start.Lost) > 0 || start.Back.Places != nil {
		t.Fatalf("the move back ended with %d and\n%s\nthe start %+v, want it at message %d\nstderr:\n%s", code, result, start, finished, run.errout.String())
	}

	last := m.mail(t, m.Follows, "on legacy again")
	m.awaitConfirmed(t, last)
	run = m.start(t)
	m.awaitPermission(t)
	m.kill()
	run.end(t)
	if record, _ := m.record(t); record.Change.Place != 3 || record.Change.Start.Seq < last || record.Change.Start.Reason != "" {
		t.Errorf("the second move to native starts at %+v, want it at message %d or later", record.Change.Start, last)
	}
}
