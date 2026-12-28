package markcheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

const (
	standingMarks = 21700
	wokenAtOnce   = 1000
	busiest       = 300
	messageBytes  = 1670
	hour          = 8 * time.Second
)

func TestWakeTime1AtTenTimesTodaysLoad(t *testing.T) {
	w := startWorld(t)
	w.ages.minute = time.Minute
	w.fresh()
	t.Log(machine(w.cluster.Servers[0].StoreDir()))
	began := time.Now()
	c := w.startCrowd(standingMarks)
	stored := time.Now()
	f := w.startFanout("fanout-1", 0, 1)
	for asleep := 0; asleep < standingMarks; asleep = c.asleep() {
		testwait.Eventually(t, "more agents sleep", func() bool { return c.asleep() > asleep })
	}
	t.Logf("%d marks stored in %s, and answered in %s", standingMarks, stored.Sub(began), time.Since(stored))

	report := w.startReport(f)
	_, sample := report.next()
	require.EqualValues(t, standingMarks, sample[standingSeries])
	require.InDelta(t, time.Since(began).Seconds(), sample[oldestSeries], 3)
	require.Zero(t, sample[waitsSeries])

	js, err := jetstream.New(w.connect(adminName), jetstream.WithPublishAsyncMaxPending(wokenAtOnce))
	require.NoError(t, err)
	w.publishes(directPrefix+c.sessions[2*wokenAtOnce], "first")
	first := 0
	testwait.Eventually(t, "fan-out has read all marks at its start, and notices the end of one", func() bool {
		first, sample = report.next()
		return sample[standingSeries] == standingMarks-1
	})

	l := w.startLoad(busiest, messageBytes)
	for i, over := range []time.Duration{20 * time.Second, 0} {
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
}

type spread []time.Duration

func (s spread) at(percent int) time.Duration { return s[len(s)*percent/100] }

func (s spread) String() string {
	return fmt.Sprintf("50%% %s, 90%% %s, 99%% %s, the last %s", s.at(50), s.at(90), s.at(99), s[len(s)-1])
}

type wakeTimes struct{ copied, answered, heard, woken spread }

func (w *world) timesOf(sessions []string, wakes []wake) wakeTimes {
	w.t.Helper()
	storedAt := func(store, subject string) time.Time {
		stream, err := w.js.Stream(testwait.Context(w.t), store)
		require.NoError(w.t, err)
		message, err := stream.GetLastMsgForSubject(testwait.Context(w.t), subject)
		require.NoError(w.t, err)
		return message.Time
	}
	var times wakeTimes
	for i, session := range sessions {
		sent := storedAt(logStore, directPrefix+session)
		answer, err := native.DecodeAnswer(wakes[i].text)
		require.NoError(w.t, err)
		copied := storedAt(mailboxStore, mailboxPrefix+session)
		times.copied = append(times.copied, copied.Sub(sent))
		times.answered = append(times.answered, answer.Since.Sub(sent))
		times.heard = append(times.heard, wakes[i].at.Sub(sent))
		times.woken = append(times.woken, wakes[i].at.Sub(copied))
	}
	for _, all := range []spread{times.copied, times.answered, times.heard, times.woken} {
		slices.Sort(all)
	}
	return times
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
