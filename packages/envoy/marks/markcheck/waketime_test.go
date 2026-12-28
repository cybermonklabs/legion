package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markowner"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	standingMarks = 21700
	wokenAtOnce   = 1000
	busiest       = 300
	messageBytes  = 1670
	hour          = 8 * time.Second
)

func TestWakeTime1AtTenTimesTodaysLoad(t *testing.T) {
	w := startWorldOnDisk(t)
	w.ages.minute = time.Minute
	w.fresh()
	t.Log(machine(w.cluster.Servers[0].StoreDir()))
	began := time.Now()
	c := w.startCrowd(standingMarks)
	stored := time.Now()
	f := w.startFanout("fanout-1", 0, 1)
	report := w.startReport(f)
	before := int64(0)
	testwait.Eventually(t, "fan-out has compared each mark with its answer", func() bool {
		report.next()
		now := f.asked.Load()
		isDone := now >= standingMarks && now == before
		before = now
		return isDone
	})
	t.Logf("%d marks and their answers stored in %s, and compared in %s", standingMarks, stored.Sub(began), time.Since(stored))
	require.Equal(t, standingMarks, c.asleep(), "each agent sleeps on")
	_, sample := report.next()
	require.EqualValues(t, standingMarks, sample[standingSeries])
	require.InDelta(t, time.Since(began).Seconds(), sample[oldestSeries], 3)
	require.Zero(t, sample[waitsSeries])

	js, err := jetstream.New(w.connect(adminName), jetstream.WithPublishAsyncMaxPending(wokenAtOnce))
	require.NoError(t, err)
	w.publishes(directPrefix+c.sessions[2*wokenAtOnce], "first")
	first := report.serves(8, "one agent has started, from the log to the owner", func(sample map[string]float64) bool {
		return sample[standingSeries] == standingMarks-1
	})

	l := w.startLoad(busiest, messageBytes)
	for i, over := range []time.Duration{10 * time.Second, 0} {
		sessions := c.sessions[i*wokenAtOnce : (i+1)*wokenAtOnce]
		start := time.Now()
		for n, session := range sessions {
			testwait.Pause(time.Until(start.Add(over * time.Duration(n) / wokenAtOnce)))
			_, err := js.PublishAsync(directPrefix+session, []byte("SECRET text"))
			require.NoError(t, err)
		}
		testwait.Eventually(t, "the owner hears of each message", func() bool { return c.heard(sessions) != nil })
		times := w.timesOf(sessions, c.heard(sessions))
		t.Logf("%d messages over %s, beside %.0f others a second", len(sessions), over, l.perSecond())
		t.Logf("  to the copy: %s", times.copied)
		t.Logf("  to the answer: %s", times.answered)
		t.Logf("  to the owner: %s", times.heard)
		t.Logf("  from the copy to the owner: %s", times.woken)
		if over > 0 {
			require.LessOrEqual(t, times.heard.at(99), 2*time.Second, "from the log to the owner")
		}
		require.LessOrEqual(t, times.woken.at(99), 2*time.Second, "from the copy to the owner")
		for _, wake := range c.heard(sessions) {
			var fields map[string]any
			require.NoError(t, json.Unmarshal(wake.text, &fields))
			delete(fields, "id")
			delete(fields, "state")
			delete(fields, "since")
			require.Empty(t, fields, "a wake says nothing of the mail")
		}
	}
	testwait.Eventually(t, "no mark of a started agent stands", func() bool { return c.stillMarked(c.sessions[:2*wokenAtOnce]) == 0 })
	require.Zero(t, l.refused.Load())
	require.InDelta(t, busiest, l.perSecond(), busiest/20)
	report.falls(waitsSeries)
	last, sample := report.next()
	require.EqualValues(t, standingMarks-2*wokenAtOnce-1, sample[standingSeries])
	silent := map[int]bool{}
	for number := first; number <= last; number++ {
		silent[number] = false
	}
	report.judged(hour, silent)
	t.Logf("the whole case took %s", time.Since(began))
}

type spread []time.Duration

func (s spread) at(percent int) time.Duration { return s[len(s)*percent/100] }

func (s spread) String() string {
	return fmt.Sprintf("50%% %s, 90%% %s, 99%% %s, the last %s", s.at(50), s.at(90), s.at(99), s[len(s)-1])
}

type wakeTimes struct{ copied, answered, heard, woken spread }

func (w *world) timesOf(sessions []string, wakes []wake) wakeTimes {
	w.t.Helper()
	log, err := w.js.Stream(testwait.Context(w.t), logStore)
	require.NoError(w.t, err)
	mailbox, err := w.js.Stream(testwait.Context(w.t), mailboxStore)
	require.NoError(w.t, err)
	n := len(sessions)
	times := wakeTimes{make(spread, n), make(spread, n), make(spread, n), make(spread, n)}
	w.sideBySide(n, func(ctx context.Context, i int) error {
		sent, err := log.GetLastMsgForSubject(ctx, directPrefix+sessions[i])
		if err != nil {
			return err
		}
		copied, err := mailbox.GetLastMsgForSubject(ctx, mailboxPrefix+sessions[i])
		if err != nil {
			return err
		}
		answer, err := native.DecodeAnswer(wakes[i].text)
		times.copied[i], times.answered[i] = copied.Time.Sub(sent.Time), answer.Since.Sub(sent.Time)
		times.heard[i], times.woken[i] = wakes[i].at.Sub(sent.Time), wakes[i].at.Sub(copied.Time)
		return err
	})
	for _, all := range []spread{times.copied, times.answered, times.heard, times.woken} {
		slices.Sort(all)
	}
	return times
}

// sideBySide does act for each number below n, on 32 of them at once.
func (w *world) sideBySide(n int, act func(ctx context.Context, i int) error) {
	w.t.Helper()
	ctx := testwait.Context(w.t)
	failures := make([]error, n)
	slots := make(chan struct{}, 32)
	var all sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		all.Go(func() {
			defer func() { <-slots }()
			failures[i] = act(ctx, i)
		})
	}
	all.Wait()
	require.NoError(w.t, errors.Join(failures...))
}

func TestWakeTime2AnOwnerThatWasDownFindsTheWake(t *testing.T) {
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
	require.WithinDuration(t, sent, c.mail(ownerA, "a1").Since, 2*time.Second, "the wake is as it was written")
	c.owner = c.startOwner("owner-2", ownerA, c.owner.book)
	testwait.Eventually(t, "the owner finds the wake", func() bool { return a.has("while the owner is down") })
	c.runs("a1")
	handled := report.falls(waitsSeries)

	c.fanout.ends()
	report.of(nil)
	stopped, _ := report.next()
	testwait.Eventually(t, "ten samples are missing", func() bool { missing, _ := report.next(); return missing > stopped+11 })
	report.judged(hour, map[int]bool{awake: false, asleep: false, late: true, handled: false, stopped + 11: true})
}

func TestWakeTime3AWakeThatIsReadAndNotActedOnFiresTheHourRule(t *testing.T) {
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
	c := begin(t, func(w *world) { w.withoutMinute = true })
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

func machine(dir string) string {
	processor := "an unknown processor"
	if text, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		if _, after, isNamed := strings.Cut(string(text), "model name"); isNamed {
			processor, _, _ = strings.Cut(strings.TrimLeft(after, "\t :"), "\n")
		}
	}
	var at, disk string
	if text, err := os.ReadFile("/proc/self/mounts"); err == nil {
		for line := range strings.Lines(string(text)) {
			fields := strings.Fields(line)
			if len(fields) > 2 && strings.HasPrefix(dir, fields[1]) && len(fields[1]) >= len(at) {
				at, disk = fields[1], fields[0]+" as "+fields[2]
			}
		}
	}
	return fmt.Sprintf("%d of %d processors, %s; the three servers' stores on %s", runtime.GOMAXPROCS(0), runtime.NumCPU(), processor, disk)
}

func TestWakeTime5APassOverEveryAgentEndsInTimeAndHoldsNoWakeBack(t *testing.T) {
	w := startWorldOnDisk(t)
	w.fresh()
	t.Log(machine(w.cluster.Servers[0].StoreDir()))
	c := w.storeCrowd(standingMarks)
	side, err := markstore.NewOwner(w.connect(ownerA), ownerA)
	require.NoError(t, err)
	store, err := side.Store(testwait.Context(t))
	require.NoError(t, err)
	s := &sleepers{Owner: side, delay: 5 * time.Millisecond, rows: map[string]sleeper{}}
	for i, session := range c.sessions {
		s.rows[session] = sleeper{agent: marks.Agent{State: marks.AgentSuspending, MarkID: c.ids[i], MarkStore: store, SuspendedAt: time.Now()}}
	}
	began := time.Now()
	loop := markowner.New(s, s, markowner.Options{PassEvery: 3 * time.Second, Passed: s.hasPassed, Failed: s.fails})
	w.start(0, func(ctx context.Context) error { loop.Run(ctx); return nil })
	testwait.Eventually(t, "the owner looks at the answers of agents that all sleep", func() bool { _, reads := s.timed(); return reads > 3*standingMarks })
	s.mu.Lock()
	t.Logf("%d agents frozen in %s", standingMarks, s.slowSince.Sub(began))
	s.mu.Unlock()

	last := c.sessions[standingMarks-1]
	waits, err := native.EncodeAnswer(native.Answer{ID: s.see(last).agent.MarkID, State: native.AnswerStateWaits, Since: time.Now()})
	require.NoError(t, err)
	message := nats.NewMsg(key{fanoutStore, native.MarkKindMail + "." + ownerA + "." + last}.subject())
	message.Data = waits
	js, err := jetstream.New(w.connect(adminName))
	require.NoError(t, err)
	sent := time.Now()
	_, err = js.PublishMsg(testwait.Context(t), message)
	require.NoError(t, err)
	testwait.Eventually(t, "the wake is heard in the middle of the pass", func() bool { return s.see(last).agent.State == marks.AgentStarting })
	heard := s.see(last).at.Sub(sent)
	took, _ := s.timed()
	require.Zero(t, took, "the pass runs on")
	require.Less(t, heard, 2*time.Second)

	testwait.Eventually(t, "the pass ends", func() bool { took, _ = s.timed(); return took > 0 })
	t.Logf("a pass over %d agents took %s with %s for each look and each read, and a wake in the middle %s", standingMarks, took, s.delay, heard)
	require.Less(t, took, markowner.PassEvery)
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Equal(t, standingMarks-1, s.asleep, "no other agent is started")
	require.Empty(t, s.failures)
}
