package live_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (m *mover) hearsNext(t *testing.T, want ...string) {
	t.Helper()
	for len(want) > 0 {
		got := string(m.client.Next(t).Msg.Data)
		at := slices.IndexFunc(want, func(text string) bool { return strings.Contains(got, text) })
		if at < 0 {
			t.Fatalf("the session got\n%s\nwant one of %q and nothing else", got, want)
		}
		want = slices.Delete(want, at, at+1)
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

	onNative := m.NewSide(t, s.log)
	onNative.SessionRecords(t)
	onNative.Draws("", 0)
	m.KeepsLists(t)
	cameBy := uint64(1)
	list := onNative.States(1, 0, listentry.List{Topics: []string{m.Follows}, CameBy: &cameBy})
	finished, unread := m.mail(t, m.Follows, "finished on native"), m.mail(t, m.Follows, "unread on native")
	onNative.ServesSince(list, finished, unread)

	heard := m.client.Frames()
	onNative.EndsItsList(list, func() {
		m.mail(t, m.Follows, "while the move is open")
		m.hasTheListenerAsk(t)
		if now := m.client.Frames(); now != heard {
			t.Errorf("the old side delivered %d messages before the record closed", now-heard)
		}
	})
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
	m.hearsNext(t, "unread on native")
	m.hearsNext(t, "while the move is open")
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
