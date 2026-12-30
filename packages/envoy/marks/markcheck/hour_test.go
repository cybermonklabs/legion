package markcheck

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

// The load sends on while the log refuses each message for want of room. Its rate is what the servers have stored.
func TestWakeTime1TheRateBesideTheWakesIsWhatTheServersStored(t *testing.T) {
	t.Parallel()
	const perSecond = 100
	w := startWorld(t)
	w.fresh()
	l := w.startLoad(perSecond, 3250)
	l.reachesItsRate()
	ctx := testwait.Context(t)
	log, err := w.js.Stream(ctx, logStore)
	require.NoError(t, err)
	config := log.CachedInfo().Config
	config.Discard, config.MaxMsgs = jetstream.DiscardNew, int64(log.CachedInfo().State.Msgs)
	_, err = w.js.UpdateStream(ctx, config)
	require.NoError(t, err)
	testwait.Eventually(t, "the log refuses a message", func() bool { return l.refused.Load() > 0 })
	before := l.progress()
	time.Sleep(2 * time.Second)
	stored, _ := l.progress().since(before)
	require.False(t, l.holds(stored), "the servers have stored no message meanwhile")
	require.Zero(t, stored)
	log, err = w.js.Stream(ctx, logStore)
	require.NoError(t, err)
	l.ends()
	require.EqualValues(t, log.CachedInfo().State.LastSeq, l.stored.Load())
}

func TestWakeTime2AnOwnerThatWasDownFindsTheWake(t *testing.T) {
	t.Parallel()
	c := begin(t, func(w *world) { w.ages.log, w.ages.renew = 2*hour, hour/2 })
	report := c.startReport(c.fanout)
	awake, sample := report.next()
	require.Equal(t, map[string]float64{standingSeries: 0, oldestSeries: 0, waitsSeries: 0}, sample, "no mark stands")
	a := c.agent("a1", statement{})
	c.owns(a)
	c.freezes("a1")
	asleep, _ := report.next()

	c.owner.ends()
	sent := time.Now()
	c.publishes(directPrefix+"a1", "while the owner is down")
	late := report.reaches(waitsSeries, hour.Seconds()+1)
	log, err := c.js.Stream(testwait.Context(t), logStore)
	require.NoError(t, err)
	testwait.Eventually(t, "the log has dropped the message", func() bool {
		_, err := log.GetLastMsgForSubject(testwait.Context(t), directPrefix+"a1")
		return errors.Is(err, jetstream.ErrMsgNotFound)
	})
	require.True(t, a.frozen())
	answer := c.mail(ownerA, "a1")
	require.NotNil(t, answer, "the wake is as it was written")
	require.WithinDuration(t, sent, answer.Since, 2*time.Second, "the wake is as it was written")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	testwait.Eventually(t, "the owner finds the wake", func() bool { return a.has("while the owner is down") })
	c.runs("a1")
	handled := report.falls(waitsSeries)
	report.judged(hour, map[int]bool{awake: false, asleep: false, late: true, handled: false})
}

func TestWakeTime3AWakeThatIsReadAndNotActedOnFiresTheHourRule(t *testing.T) {
	t.Parallel()
	c := begin(t)
	report := c.startReport(c.fanout)
	a := c.agent("a1", statement{})
	c.owns(a)
	c.owner.hasNoRoom.Store(true)
	c.freezes("a1")
	c.publishes(directPrefix+"a1", "no machine has room")
	testwait.Eventually(t, "the owner has read the wake", func() bool { return c.owner.book.see("a1").State == marks.AgentStarting })
	number := report.reaches(waitsSeries, hour.Seconds()+1)
	_, sample := report.next()
	_, mark := c.standing(ownerA, "a1")
	require.InDelta(t, time.Since(mark.At).Seconds(), sample[oldestSeries], 2)
	require.InDelta(t, time.Since(c.mail(ownerA, "a1").Since).Seconds(), sample[waitsSeries], 2)
	require.EqualValues(t, 1, sample[standingSeries])
	c.owner.hasNoRoom.Store(false)
	testwait.Eventually(t, "the agent has its message", func() bool { return a.has("no machine has room") })
	report.judged(hour, map[int]bool{number: true, report.falls(waitsSeries): false})
}

func TestWakeTime4TheNextOwnerOfTheSliceWakes(t *testing.T) {
	t.Parallel()
	c := begin(t)
	a := c.agent("a1", statement{})
	c.owns(a)
	c.freezes("a1")
	written, _ := c.hold("fanout-1 writes waits")
	c.publishes(directPrefix+"a1", "copied and not told")
	written()
	c.copied("a1")
	c.fanout.ends()
	require.Equal(t, native.AnswerStateNone, c.mail(ownerA, "a1").State)
	c.fanout = c.startFanout("fanout-2", 0, 1)
	testwait.Eventually(t, "the agent has its message", func() bool { return a.has("copied and not told") })
}
