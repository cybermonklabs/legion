package live_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	operatorToken = "the-token-of-the-operator"
	letterOfALoss = "some messages can have been lost or left behind"
)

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
	livetest.AnswersMoveEnd(t, s.hub.Admin, func(request native.MoveEndRequest) (native.MoveEndResult, *native.SessionCallRefusal) {
		return native.MoveEndResult{Status: native.MoveEndStatusEnded, End: request.Entry, Left: &native.MoveEndLeft{Known: true, Sessions: []string{}, Senders: []string{}}}, nil
	})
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

func (m *movedSession) wentBack(t *testing.T, fanout livetest.NewSide) {
	t.Helper()
	fanout.Hub, fanout.T = m.Hub, t
	stay, left := uint64(1), uint64(2)
	var change sessionmove.Change
	m.atSignIn(func() {
		m.service.Move(strings.Repeat("2", 32), native.SideLegacy)
		change = m.service.Changes[1]
	})
	fanout.States(2, m.finished, listentry.List{Topics: []string{m.Follows}, Ended: "move", CameBy: &stay, LeftBy: &left})
	record, err := native.EncodeTransfer(native.Transfer{
		State: native.TransferClosed, SessionID: m.ID, TransferID: change.TransferID, To: native.SideLegacy, OpenedAt: change.At, Run: change.TransferID, Log: fanout.LogID,
		Change: &native.TransferChange{
			TransferID: change.TransferID, Place: change.Place, Link: change.Link, At: change.At, Side: native.SideLegacy,
			Start: &native.TransferStart{Seq: m.finished, Source: native.StartSourceNewSide, Log: fanout.LogID, Topics: []string{m.Follows}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Put(t, native.TransfersBucket, record)
	m.client = listenertest.StartStandIn(t, m.Admin, m.ID, listenertest.Done)
	m.servedAgain(t)
	m.hearsNext(t, "unread on native")
	m.awaitConfirmed(t, m.unread)
}

func (m *movedSession) damaged(t *testing.T) {
	t.Helper()
	m.Put(t, native.TransfersBucket, []byte(livetest.Words))
}

func (m *movedSession) startsRepair(t *testing.T) *moveRun {
	t.Helper()
	return m.starts(t, "repair", "--operator-token-file", m.operator)
}

func (r *moveRun) repaired(t *testing.T, want string) {
	t.Helper()
	if result, code := r.end(t); code != sessionmove.ExitDone || result != want {
		t.Fatalf("the repair ended with %d and\n%swant\n%s\nstderr:\n%s", code, result, want, r.errout.String())
	}
}

func (m *movedSession) servedAgain(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the listener to serve the session again", func() (string, bool) {
		answer := m.registers(t, m.Follows)
		return answer.body, answer.status == http.StatusOK
	})
}

func TestADamagedRecordIsRepaired(t *testing.T) {
	t.Parallel()
	_, s := standOnThreeServers(t)
	fanout := s.servesNative(t)
	without, with, stays := s.movedToNative(t, fanout, "went back without a consumer"), s.movedToNative(t, fanout, "went back with its consumer"), s.movedToNative(t, fanout, "on native")
	t.Run("gone back, and its consumer is gone", func(t *testing.T) {
		t.Parallel()
		m := without
		m.wentBack(t, fanout)
		m.killedAtRequest(t, 1, false)
		m.hasTheListenerAsk(t)
		if err := m.JS.DeleteConsumer(bus.Stream, m.consumer(t).Name); err != nil {
			t.Fatal(err)
		}
		m.damaged(t)
		m.mail(t, m.Follows, "waits for the repair")
		m.isRefused(t, "before the repair")

		first := func(number int, _ native.Transfer) bool { return number == 1 }
		m.actionKilledAtWrite(t, "repair", first, false, "--operator-token-file", m.operator)
		if entry, err := m.Bucket(t, native.TransfersBucket).Get(m.ID); err != nil || string(entry.Value()) != livetest.Words {
			t.Fatalf("the repair that was killed before its first write left the record %v, %v", entry, err)
		}
		m.isRefused(t, "after the repair that was killed before its first write")
		m.actionKilledAtWrite(t, "repair", first, true, "--operator-token-file", m.operator)
		run := m.startsRepair(t)
		m.servedAgain(t)
		run.repaired(t, fmt.Sprintf("repaired: legacy serves %s after %d, change 2\n  messages may be missing since TIME or earlier, and the agent is told\n  stays behind: its own unread mail since TIME, as far as it is on topics that it no longer follows\n", m.ID, m.finished))
		m.hearsNext(t, letterOfALoss, "unread on native", "waits for the repair")

		record, revision := m.record(t)
		if answer := m.comesLate(); answer.Code != http.StatusConflict || m.signedInPath() != string(native.SideLegacy) {
			t.Errorf("the late request of the earlier run got %d %s, and the sign-in says %s", answer.Code, answer.Body, m.signedInPath())
		}
		if _, now := m.record(t); now != revision || record.Change.Place != 2 || record.Change.Side != native.SideLegacy {
			t.Errorf("the record is %+v at revision %d, and then %d", record, revision, now)
		}
		m.awaitConfirmed(t, m.mail(t, m.Follows, "after the repair"))
		m.hearsNext(t, "after the repair")
	})
	t.Run("gone back, and its consumer stands", func(t *testing.T) {
		t.Parallel()
		m := with
		m.wentBack(t, fanout)
		stood := m.consumer(t)
		m.damaged(t)
		if answer := m.registers(t, m.Follows, m.Follows+".too"); answer.status != http.StatusServiceUnavailable || !strings.Contains(answer.body, `"path_unknown"`) {
			t.Errorf("with a damaged record a registration for one more topic answered %d %s, want 503 path_unknown", answer.status, answer.body)
		}
		m.startsRepair(t).repaired(t, "repaired: legacy serves "+m.ID+", change 2. It goes on where it was.\n  messages may be missing since TIME or earlier, and the agent is told\n")
		m.servedAgain(t)
		m.hearsNext(t, letterOfALoss)
		m.mail(t, m.Follows, "after the repair")
		m.hearsNext(t, "after the repair")
		if now := m.consumer(t); now == nil || !now.Created.Equal(stood.Created) {
			t.Errorf("the consumer was %+v and is %+v", stood, now)
		}
	})
	t.Run("on native", func(t *testing.T) {
		t.Parallel()
		m := stays
		m.damaged(t)
		m.startsRepair(t).repaired(t, "repaired: native serves "+m.ID+", change 1. It goes on where it was.\n")
		record, _ := m.record(t)
		start := record.Change.Start
		if record.State != native.TransferClosed || record.Change.Side != native.SideNative || record.Change.Place != 1 || start.Source != native.StartSourceNewSide || start.Reason != "" || len(start.Lost) > 0 || start.Seq >= m.finished {
			t.Errorf("the record is %+v, and its start %+v", record, start)
		}
		if !mailrules.MoveAccess(mailrules.MoveAccessFacts{State: string(record.State), LastCameBy: 1, RecordChange: record.Change.Place, OnNewPath: record.Change.Side == native.SideNative}).Serve {
			t.Errorf("the read service does not serve a session with the record %+v", record)
		}
		m.hasTheListenerAsk(t)
		if stands := m.consumer(t); stands != nil {
			t.Errorf("the listener has the consumer %+v", stands)
		}
	})
}
