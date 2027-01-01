//go:build natslive

package privatelist

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

type wire struct {
	bus.JetStreamAPI
	ended          <-chan struct{}
	silent         atomic.Bool
	lost, answered atomic.Int64
}

func (w *wire) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	if w.silent.Load() {
		w.lost.Add(1)
		<-w.ended
		return nil, context.Canceled
	}
	answer, err := w.Requests.RequestWithContext(ctx, subject, body)
	if err == nil {
		w.answered.Add(1)
	}
	return answer, err
}

type follower struct {
	*Reader
	t                 *testing.T
	conn              *nats.Conn
	clock             *clocktest.Fake
	questions, values *wire
	endings           chan error
	stop              func()
}

func (h hub) follow(url string) *follower {
	h.t.Helper()
	conn, err := testnats.AwaitConnectSeed(h.t, url, "", nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond),
		func(options *nats.Options) error { options.AllowReconnect = true; return nil })
	require.NoError(h.t, err)
	h.t.Cleanup(conn.Close)
	ctx, cancel := context.WithCancel(context.Background())
	f := &follower{t: h.t, conn: conn, clock: clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)), endings: make(chan error, 64)}
	f.Reader = New(conn, f.clock, func(err error) { f.endings <- err }, nil)
	f.questions, f.values = &wire{JetStreamAPI: f.Reader.questions, ended: ctx.Done()}, &wire{JetStreamAPI: f.Reader.values, ended: ctx.Done()}
	f.Reader.questions, f.Reader.values = bus.JetStreamAPI{Requests: f.questions}, bus.JetStreamAPI{Requests: f.values}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		f.Run(ctx)
	}()
	f.stop = sync.OnceFunc(func() {
		cancel()
		testwait.ReceiveInCleanup(h.t, "the reader to end", ended)
	})
	h.t.Cleanup(f.stop)
	return f
}

func (f *follower) seconds(n int) {
	f.t.Helper()
	for range n {
		f.clock.AwaitArmedAt(f.t, "the next question", f.clock.Now().Add(time.Second))
		f.clock.Advance(time.Second)
	}
}

func (f *follower) awaitList(want visible.PrivateList, why string) {
	f.t.Helper()
	testwait.Until(f.t, why, func() (visible.PrivateList, bool) {
		got := f.Now()
		return got, got.State == want.State && slices.Equal(got.Projects, want.Projects)
	})
}

func (h hub) deleteList() {
	h.t.Helper()
	js, err := h.admin.JetStream(testnats.MaxWait(h.t))
	require.NoError(h.t, err)
	require.NoError(h.t, js.DeleteStream(stream))
	testwait.Until(h.t, "each server to forget the list", func() ([]string, bool) {
		without := h.cluster.WithoutInterest(prefix + "a")
		return without, len(without) == len(h.cluster.Servers)
	})
}

func (h hub) restoreList(snapshot testnats.StreamSnapshot) {
	h.t.Helper()
	var members []*nats.Conn
	for _, url := range h.cluster.URLs() {
		member := testnats.Connect(h.t, url)
		h.t.Cleanup(member.Close)
		members = append(members, member)
	}
	h.deleteList()
	require.NoError(h.t, testnats.RestoreStream(testnats.Context(h.t), h.admin, stream, snapshot, members...))
	h.cluster.AwaitBucket(h.t, bus.PrivateProjectsBucket)
}

func (h hub) lastNumber() uint64 {
	h.t.Helper()
	js, err := h.admin.JetStream(testnats.MaxWait(h.t))
	require.NoError(h.t, err)
	info, err := js.StreamInfo(stream)
	require.NoError(h.t, err)
	return info.State.LastSeq
}

func TestAChangeShowsWithinThreeSeconds(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	h.hide("AA", "123 committed")
	h.finishList()
	f := h.follow(h.cluster.URL())
	f.awaitList(whole("AA"), "the first reading")
	h.hide("BB", "124 preparing")
	f.seconds(3)
	f.awaitList(whole("AA", "BB"), "the change to show three seconds later")
	f.stop()
	require.Equal(t, visible.PrivateList{}, f.Now(), "nobody asks any more")
}

func TestTheFirstReadingIsWholeBesideAServerThatAnswersBeforeTheLeader(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	projects := []string{"AA", "BB", "CC", "DD", "EE"}
	for _, project := range projects {
		h.hide(project, "123 committed")
	}
	h.finishList()
	f := h.follow(testnats.StartLeaderlessMember(t, h.cluster.URLs()[0], stream).URL())
	f.awaitList(whole(projects...), "the first reading")
}

func TestALostAnswerHoldsUpNoLaterQuestion(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	h.hide("AA", "123 committed")
	h.finishList()
	f := h.follow(h.cluster.URL())
	f.awaitList(whole("AA"), "the first reading")
	f.questions.silent.Store(true)
	f.seconds(1)
	testwait.Until(t, "a question to be lost", func() (int64, bool) { return f.questions.lost.Load(), f.questions.lost.Load() == 1 })
	f.questions.silent.Store(false)
	h.hide("BB", "124 preparing")
	f.seconds(1)
	f.awaitList(whole("AA", "BB"), "the next question to show the change, while the lost one is open")
}

func TestALostValueEndsItsReadingAndTheNextQuestionBeginsAnother(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	h.hide("AA", "123 committed")
	h.finishList()
	relay := testnats.StartUnansweredRelayOn(t, h.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+stream)
	relay.Arm(1)
	began := time.Now()
	f := h.follow(relay.URL())
	require.ErrorIs(t, testwait.Receive(t, "the reading that lost a value to end", f.endings), context.DeadlineExceeded)
	require.Less(t, time.Since(began), bus.RequestTimeout, "the list is unread for as long")
	require.Equal(t, visible.PrivateList{}, f.Now())
	f.seconds(1)
	f.awaitList(whole("AA"), "the next reading")
}

func TestAListCountsForAMinuteWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	h.hide("AA", "123 committed")
	h.finishList()
	f := h.follow(h.cluster.URL())
	f.awaitList(whole("AA"), "the first reading")
	f.questions.silent.Store(true)
	f.seconds(60)
	testwait.Until(t, "sixty questions to be lost", func() (int64, bool) { return f.questions.lost.Load(), f.questions.lost.Load() == 60 })
	require.Equal(t, whole("AA"), f.Now(), "a minute after the last answered question")
	f.clock.AwaitArmedAt(t, "the next question", f.clock.Now().Add(time.Second))
	f.clock.Advance(time.Nanosecond)
	require.Equal(t, visible.PrivateList{}, f.Now(), "after more than a minute")
	f.questions.silent.Store(false)
	f.clock.Advance(time.Second)
	f.awaitList(whole("AA"), "the leader to answer again")
}

func TestAListBehindAShownChangeIsUnreadAtOnce(t *testing.T) {
	t.Parallel()
	another := func(store string) func(hub) {
		return func(h hub) {
			last := h.lastNumber()
			h.deleteList()
			h.createList(store)
			h.hide("CC", "125 preparing")
			h.hide("DD", "126 preparing")
			require.Equal(h.t, last, h.finishList())
		}
	}
	for _, row := range []struct {
		name   string
		change func(hub)
	}{
		{"a_change", func(h hub) { h.hide("CC", "125 preparing") }},
		{"another_store_with_the_same_number", another("private-b")},
		{"a_store_without_a_name", another("")},
		{"no_store", hub.deleteList},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.createList("private-a")
			h.hide("AA", "123 committed")
			h.hide("BB", "124 preparing")
			h.finishList()
			f := h.follow(h.cluster.URL())
			f.awaitList(whole("AA", "BB"), "the first reading")
			f.values.silent.Store(true)
			row.change(h)
			f.seconds(1)
			f.awaitList(visible.PrivateList{}, "the list to be unread, while no value is read")
		})
	}
}

func TestARestoredListIsReadOnceTheLastReadingHasRunOut(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	h.hide("AA", "123 committed")
	last := h.finishList()
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), h.admin, stream)
	require.NoError(t, err)
	h.hide("BB", "124 preparing")
	f := h.follow(h.cluster.URL())
	f.awaitList(whole("AA", "BB"), "the first reading")

	h.restoreList(snapshot)
	require.Equal(t, last, h.lastNumber())

	before := f.questions.answered.Load()
	f.seconds(60)
	testwait.Until(t, "sixty answers with the lower number", func() (int64, bool) {
		answered := f.questions.answered.Load() - before
		return answered, answered == 60
	})
	require.Equal(t, whole("AA", "BB"), f.Now(), "a lower number is no answer for a minute")
	f.seconds(1)
	f.awaitList(whole("AA"), "the restored list to be read")
	require.Zero(t, f.conn.Stats().Reconnects, "all of this on one connection")
}

func TestARestoredListThatComesToTheSameNumberIsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		after []string
	}{
		{"the_same_number", []string{"CC"}},
		{"one_number_higher", []string{"CC", "DD"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.createList("private-a")
			h.hide("AA", "123 committed")
			h.finishList()
			snapshot, err := testnats.SnapshotStream(testnats.Context(t), h.admin, stream)
			require.NoError(t, err)
			last := h.hide("BB", "124 preparing")
			f := h.follow(h.cluster.URL())
			f.awaitList(whole("AA", "BB"), "the first reading")

			h.restoreList(snapshot)
			before := f.questions.answered.Load()
			f.seconds(1)
			testwait.Until(t, "an answer with the lower number", func() (int64, bool) {
				answered := f.questions.answered.Load() - before
				return answered, answered == 1
			})
			require.Equal(t, whole("AA", "BB"), f.Now(), "a lower number is no answer yet")

			for i, project := range row.after {
				require.Equal(t, last+uint64(i), h.hide(project, "125 committed"))
			}
			f.seconds(3)
			f.awaitList(whole(append([]string{"AA"}, row.after...)...), "what became private after the restore")
			require.Zero(t, f.conn.Stats().Reconnects, "all of this on one connection")
		})
	}
}

func TestARestoredConnectionHasNoListUntilItHasReadIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createList("private-a")
	h.hide("AA", "123 committed")
	h.finishList()
	relay := testnats.StartUnansweredRelayOn(t, h.cluster.URLs()[0], "unused")
	f := h.follow(relay.URL())
	f.awaitList(whole("AA"), "the first reading")
	relay.Drop()
	testwait.Until(t, "the connection to stand again", func() (uint64, bool) {
		reconnects := f.conn.Stats().Reconnects
		return reconnects, reconnects > 0 && f.conn.IsConnected()
	})
	require.Equal(t, visible.PrivateList{}, f.Now())
	got := make(chan visible.PrivateList, 1)
	go func() { got <- f.Await(testnats.Context(t)) }()
	f.seconds(1)
	require.Equal(t, whole("AA"), testwait.Receive(t, "the first reading of the new connection", got))
}
