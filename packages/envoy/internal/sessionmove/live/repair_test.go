package live_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const operatorToken = "the-token-of-the-operator"

type movedSession struct {
	*mover
	operator         string
	finished, unread uint64
}

func (s *stand) servesNative(t *testing.T) livetest.NewSide {
	t.Helper()
	s.hub.KeepsLists(t)
	fanout := s.hub.NewSide(t, s.log)
	fanout.SessionRecords(t)
	fanout.Draws("", 0)
	return fanout
}

func (s *stand) movedToNative(t *testing.T, fanout livetest.NewSide, name string) *movedSession {
	t.Helper()
	m := &movedSession{mover: s.mover(t, name), operator: filepath.Join(t.TempDir(), "operator")}
	if err := os.WriteFile(m.operator, []byte(operatorToken), 0o600); err != nil {
		t.Fatal(err)
	}
	fanout.Hub, fanout.T = m.Hub, t
	stay, start := uint64(1), m.mail(t, m.Follows, "before the move")
	m.atSignIn(func() {
		m.service.OperatorToken = operatorToken
		m.service.Move(strings.Repeat("1", 32), native.SideNative)
	})
	list := fanout.States(1, 0, listentry.List{Topics: []string{m.Follows}, CameBy: &stay, From: &listentry.Position{LogID: fanout.LogName(), LogSeq: start}})
	m.finished, m.unread = m.mail(t, m.Follows, "finished on native"), m.mail(t, m.Follows, "unread on native")
	fanout.ServesSince(list, m.finished, m.unread)
	return m
}

func (s *stand) wentBack(t *testing.T, fanout livetest.NewSide, name string) *movedSession {
	t.Helper()
	m := s.movedToNative(t, fanout, name)
	fanout.Hub, fanout.T = m.Hub, t
	stay, left := uint64(1), uint64(2)
	var change sessionmove.Change
	m.atSignIn(func() {
		m.service.Move(strings.Repeat("2", 32), native.SideLegacy)
		change = m.service.Changes[1]
	})
	fanout.States(2, m.finished, listentry.List{Topics: []string{m.Follows}, Ended: "move", CameBy: &stay, LeftBy: &left})
	record, err := native.EncodeTransfer(native.Transfer{
		State: native.TransferClosed, SessionID: m.ID, TransferID: change.TransferID, To: native.SideLegacy, OpenedAt: change.At, Run: change.TransferID, Log: s.log,
		Change: &native.TransferChange{
			TransferID: change.TransferID, Place: change.Place, Link: change.Link, At: change.At, Side: native.SideLegacy,
			Start: &native.TransferStart{Seq: m.finished, Source: native.StartSourceNewSide, Log: s.log, Topics: []string{m.Follows}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Put(t, native.TransfersBucket, record)
	m.client = listenertest.StartStandIn(t, m.Admin, m.ID, listenertest.Done)
	m.servedAgain(t)
	m.hearsNext(t, "unread on native", "finished on native")
	m.awaitConfirmed(t, m.unread)
	return m
}

func (m *movedSession) damaged(t *testing.T) {
	t.Helper()
	m.Put(t, native.TransfersBucket, []byte(livetest.Words))
}

func (m *movedSession) repaired(t *testing.T, want string) {
	t.Helper()
	run := m.starts(t, "repair", "--operator-token-file", m.operator)
	if result, code := run.end(t); code != sessionmove.ExitDone || result != want {
		t.Fatalf("the repair ended with %d and\n%swant\n%s\nstderr:\n%s", code, result, want, run.errout.String())
	}
}

func (m *movedSession) servedAgain(t *testing.T) (gap bool) {
	t.Helper()
	return testwait.Until(t, "the listener to serve the session again", func() (bool, bool) {
		answer := m.registers(t, m.Follows)
		return answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap, answer.status == http.StatusOK
	})
}

func TestADamagedRecordIsRepaired(t *testing.T) {
	t.Parallel()
	_, s := standOnThreeServers(t)
	fanout := s.servesNative(t)
	t.Run("gone back, and its consumer is gone", func(t *testing.T) {
		m := s.wentBack(t, fanout, "went back without a consumer")
		m.killedAtRequest(t, 1, false)
		if err := m.JS.DeleteConsumer(bus.Stream, m.consumer(t).Name); err != nil {
			t.Fatal(err)
		}
		m.damaged(t)
		m.awaitRefused(t, "the listener to refuse a session whose record is damaged")
		m.mail(t, m.Follows, "waits for the repair")
		m.isRefused(t, "before the repair")

		m.actionKilledAtWrite(t, "repair", func(number int, _ native.Transfer) bool { return number == 2 }, true, "--operator-token-file", m.operator)
		m.repaired(t, "repaired: legacy serves "+m.ID+", change 2\n")
		m.servedAgain(t)
		m.hearsNext(t, "waits for the repair", "finished on native")

		record, revision := m.record(t)
		if answer := m.comesLate(); answer.Code != http.StatusConflict || m.signedInPath() != string(native.SideLegacy) {
			t.Errorf("the late request of the earlier run got %d %s, and the sign-in says %s", answer.Code, answer.Body, m.signedInPath())
		}
		if _, now := m.record(t); now != revision || record.Change.Place != 2 || record.Change.Side != native.SideLegacy {
			t.Errorf("the record is %+v at revision %d, and then %d", record, revision, now)
		}
		m.awaitConfirmed(t, m.mail(t, m.Follows, "after the repair"))
	})
	t.Run("gone back, and its consumer stands", func(t *testing.T) {
		m := s.wentBack(t, fanout, "went back with its consumer")
		stood := m.consumer(t)
		m.damaged(t)
		m.awaitRefused(t, "the listener to refuse a session whose record is damaged")
		m.repaired(t, "repaired: legacy serves "+m.ID+", change 2. It goes on where it was.\n  messages may be missing since TIME or earlier, and the agent is told\n")
		if !m.servedAgain(t) {
			t.Error("the agent does not hear that messages may be missing")
		}
		m.mail(t, m.Follows, "after the repair")
		m.hearsNext(t, "after the repair", "on native")
		if now := m.consumer(t); now == nil || !now.Created.Equal(stood.Created) {
			t.Errorf("the consumer was %+v and is %+v", stood, now)
		}
	})
	t.Run("on native", func(t *testing.T) {
		m := s.movedToNative(t, fanout, "on native")
		m.damaged(t)
		m.repaired(t, "repaired: native serves "+m.ID+", change 1. It goes on where it was.\n")
		record, _ := m.record(t)
		start := record.Change.Start
		if record.State != native.TransferClosed || record.Change.Side != native.SideNative || record.Change.Place != 1 || start.Source != native.StartSourceNewSide || start.Reason != "" || len(start.Lost) > 0 || start.Seq >= m.finished {
			t.Errorf("the record is %+v, and its start %+v", record, start)
		}
		m.awaitRefused(t, "the listener to leave the session to native")
		if stands := m.consumer(t); stands != nil {
			t.Errorf("the listener has the consumer %+v", stands)
		}
	})
}
