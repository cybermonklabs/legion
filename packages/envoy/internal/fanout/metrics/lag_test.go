package metrics_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	fanout "github.com/sjawhar/envoy/internal/fanout/metrics"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var logStart = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

type hourlyLog struct {
	first, last uint64
	hour        int
	stored      map[uint64]int
	err         error
}

func (l *hourlyLog) Info(context.Context) (logread.Info, error) {
	return logread.Info{LogID: "log", First: l.first, Last: l.last, At: logStart.Add(time.Duration(l.hour) * time.Hour)}, l.err
}

func (l *hourlyLog) Get(_ context.Context, seq uint64) (route.Message, error) {
	if seq < l.first || seq > l.last {
		return route.Message{}, nats.ErrMsgNotFound
	}
	if hour, ok := l.stored[seq]; ok {
		return route.Message{Seq: seq, StoredAt: known(seq, hour).StoredAt}, nil
	}
	return route.Message{Seq: seq, StoredAt: known(seq, int(seq)).StoredAt}, nil
}

func known(seq uint64, hour int) look.Known {
	return look.Known{LogID: "log.loss", Seq: seq, StoredAt: logStart.Add(time.Duration(hour) * time.Hour).UnixNano()}
}

type fakeSlice struct {
	owing  slice.Owing
	counts slice.Counts
	err    error
}

func (s *fakeSlice) Owing(context.Context) (slice.Owing, error) { return s.owing, s.err }
func (s *fakeSlice) Counts() slice.Counts                       { return s.counts }

func TestLagIsTheAgeOfTheOldestOwedMessage(t *testing.T) {
	read := slice.Owing{LogID: "log.loss", Read: known(90, 90)}
	with := func(change func(*slice.Owing)) slice.Owing {
		owing := read
		change(&owing)
		return owing
	}
	for _, c := range []struct {
		name      string
		owing     slice.Owing
		log       hourlyLog
		pass      int64
		lag, late int
		unknown   bool
	}{
		{name: "caught up", owing: read},
		{name: "a copy that waits for fan-out", owing: with(func(o *slice.Owing) { o.Owed, o.Late = known(40, 40), known(70, 70) }), lag: 60, late: 30},
		{name: "mail that waits for another reason", owing: with(func(o *slice.Owing) { o.Owed = known(40, 40) }), lag: 60},
		{name: "a session that only the old-log pass knows as late", owing: read, pass: known(93, 93).StoredAt, lag: 7, late: 7},
		{name: "a mark without the time of its message", owing: with(func(o *slice.Owing) { o.Owed.Seq = 30 }), lag: 70},
		{name: "a mark whose message has ended", owing: with(func(o *slice.Owing) { o.Owed.Seq = 30 }), log: hourlyLog{first: 45}, lag: 55},
		{name: "a mark at a number that nothing has yet", owing: with(func(o *slice.Owing) { o.Owed.Seq = 91 })},
		{name: "messages above the last one read", owing: read, log: hourlyLog{last: 95}, lag: 10, late: 10},
		{name: "a place before the first read", owing: with(func(o *slice.Owing) { o.Read, o.Begins = known(60, 60), true }), lag: 39, late: 39},
		{name: "a place whose next message has ended", owing: with(func(o *slice.Owing) { o.Read, o.Begins = known(60, 60), true }), log: hourlyLog{first: 80}, lag: 20, late: 20},
		{name: "a log that lost its end", owing: with(func(o *slice.Owing) { o.Stopped = native.FanoutStopSignNote }), log: hourlyLog{last: 85}},
		{name: "a new message in a log that lost its end", owing: with(func(o *slice.Owing) { o.Stopped = native.FanoutStopSignNote }), log: hourlyLog{last: 85, stored: map[uint64]int{85: 97}}, lag: 10, late: 10},
		{name: "a takeover that has not read the marks", owing: with(func(o *slice.Owing) { o.Begins, o.Partial = true, true }), unknown: true},
		{name: "a takeover with unread messages that has not read the marks", owing: with(func(o *slice.Owing) { o.Begins, o.Partial = true, true }), log: hourlyLog{last: 92}, lag: 9, late: 9},
		{name: "a place in another log", owing: with(func(o *slice.Owing) { o.LogID = "earlier.loss" }), unknown: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			registry := metrics.New()
			log := c.log
			log.first, log.last, log.hour = cmp.Or(log.first, 1), cmp.Or(log.last, 90), 100
			s := fanout.New(registry, clocktest.New(logStart)).Slice(3, &log)
			s.Runs(&fakeSlice{owing: c.owing}, func() int64 { return c.pass })
			if err := s.Sample(t.Context()); (err != nil) != c.unknown {
				t.Fatalf("the sample gives %v, want an error: %t", err, c.unknown)
			}
			got := served(t, registry)
			lag, known := got[of(lagSeries, 3)]
			late := got[of(lateSeries, 3)]
			if known == c.unknown || lag != float64(c.lag*3600) || late != float64(c.late*3600) {
				t.Errorf("the series exist: %t, with a lag of %v hours and a late value of %v, want %t, %d and %d", known, lag/3600, late/3600, !c.unknown, c.lag, c.late)
			}
		})
	}
}

func TestUnreadMailAfterAQuietTimeCountsFromTheLastLookThatFoundNone(t *testing.T) {
	registry := metrics.New()
	log := &hourlyLog{first: 1, last: 90, hour: 200}
	s := fanout.New(registry, clocktest.New(logStart)).Slice(3, log)
	s.Runs(&fakeSlice{owing: slice.Owing{LogID: "log.loss", Read: known(90, 90)}}, noPass)
	for _, c := range []struct {
		hour int
		last uint64
		want int
	}{{200, 90, 0}, {203, 91, 3}, {208, 92, 8}, {209, 90, 0}} {
		log.hour, log.last = c.hour, c.last
		if err := s.Sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := served(t, registry); got[of(lagSeries, 3)] != float64(c.want*3600) || got[of(lateSeries, 3)] != float64(c.want*3600) {
			t.Fatalf("with the log at %d in hour %d the lag is %v hours and the late value %v, want %d", c.last, c.hour, got[of(lagSeries, 3)]/3600, got[of(lateSeries, 3)]/3600, c.want)
		}
	}
}

func TestEachFaultIsCountedByItsName(t *testing.T) {
	registry := metrics.New()
	s := fanout.New(registry, clocktest.New(logStart)).Slice(3, &hourlyLog{first: 1, last: 90, hour: 100})
	counted := func() map[string]float64 {
		got := map[string]float64{}
		for _, fault := range []string{"form_refused", "older_row", "place_lost", "damaged_copy", "copy_not_found", "copy_impossible", "no_border", "search_unanswered"} {
			value, stands := served(t, registry)[fmt.Sprintf("envoy_fanout_partition_faults_total{partition=\"3\",fault=%q}", fault)]
			if !stands {
				t.Errorf("the fault %s has no series", fault)
			}
			got[fault] = value
		}
		return got
	}
	want := map[string]float64{"form_refused": 0, "older_row": 0, "place_lost": 0, "damaged_copy": 0, "copy_not_found": 0, "copy_impossible": 0, "no_border": 0, "search_unanswered": 0}
	if got := counted(); !maps.Equal(got, want) {
		t.Errorf("before the first fault %v are counted, want %v", got, want)
	}
	s.Finds(slice.FormRefused)
	s.Finds(slice.PlaceLost)
	s.Runs(&fakeSlice{counts: slice.Counts{FormsRefused: 1, OlderRows: 2, PassedNewer: 3, MissingCopies: 4, CopiesMissing: 6, CopiesImpossible: 7, NoBorder: 8, SearchesUnanswered: 9}}, noPass)
	s.Runs(nil, nil)
	s.Runs(&fakeSlice{counts: slice.Counts{MissingCopies: 1}}, noPass)
	s.Runs(nil, nil)
	want = map[string]float64{"form_refused": 2, "older_row": 5, "place_lost": 1, "damaged_copy": 5, "copy_not_found": 6, "copy_impossible": 7, "no_border": 8, "search_unanswered": 9}
	if got := counted(); !maps.Equal(got, want) {
		t.Errorf("after a takeover and two runs %v are counted, want %v", got, want)
	}
}

func TestAForgedMessageIsCountedByItsReason(t *testing.T) {
	registry := metrics.New()
	s := fanout.New(registry, clocktest.New(logStart)).Slice(3, &hourlyLog{first: 1, last: 90, hour: 100})
	s.Runs(&fakeSlice{counts: slice.Counts{Forged: map[string]int64{"forged_topic": 2, "private_name": 1}}}, noPass)
	s.Runs(nil, nil)
	s.Runs(&fakeSlice{counts: slice.Counts{Forged: map[string]int64{"forged_topic": 3}}}, noPass)
	s.Runs(nil, nil)
	for reason, want := range map[string]float64{"forged_topic": 5, "private_name": 1, "lane_message_id": 0} {
		if got := served(t, registry)[fmt.Sprintf("envoy_fanout_forged_messages_total{partition=\"3\",reason=%q}", reason)]; got != want {
			t.Errorf("after two runs %v messages are counted as %s, want %v", got, reason, want)
		}
	}
}

func TestASessionSetAsideIsCountedByItsCause(t *testing.T) {
	registry := metrics.New()
	s := fanout.New(registry, clocktest.New(logStart)).Slice(3, &hourlyLog{first: 1, last: 90, hour: 100})
	want := map[string]float64{}
	for i, cause := range slice.SetAsideCauses {
		want[cause] = float64(i + 3)
		for _, sessions := range []int64{int64(i) + 1, 2} {
			s.Runs(&fakeSlice{counts: slice.Counts{SetAside: map[string]int64{cause: sessions}}}, noPass)
			s.Runs(nil, nil)
		}
	}
	for cause, sessions := range want {
		if got := served(t, registry)[fmt.Sprintf("envoy_fanout_partition_sessions_set_aside_total{partition=\"3\",cause=%q}", cause)]; got != sessions {
			t.Errorf("after two runs %v sessions are counted as set aside for %s, want %v", got, cause, sessions)
		}
	}
}

type countedLog struct {
	*hourlyLog
	asked chan struct{}
}

func (l countedLog) Info(ctx context.Context) (logread.Info, error) {
	l.asked <- struct{}{}
	return l.hourlyLog.Info(ctx)
}

func TestTheSeriesStandFromTheClaimToItsEnd(t *testing.T) {
	registry, clock := metrics.New(), clocktest.New(logStart)
	log := countedLog{&hourlyLog{first: 1, last: 90, hour: 100}, make(chan struct{})}
	values := fanout.New(registry, clock)
	counters := []string{
		of("envoy_fanout_partition_copies_stored_total", 5), of("envoy_fanout_partition_copies_stored_again_total", 5),
		of("envoy_fanout_partition_copies_refused_total", 5), of("envoy_fanout_partition_mail_ended_total", 5),
		`envoy_fanout_partition_sessions_set_aside_total{partition="5",cause="window_full"}`,
	}
	for _, reason := range []string{"lane_header_block", "lane_direct_get", "lane_message_id", "forged_topic", "forged_source", "private_name"} {
		if value, stands := served(t, registry)[fmt.Sprintf("envoy_fanout_forged_messages_total{partition=\"5\",reason=%q}", reason)]; !stands || value != 0 {
			t.Errorf("before the claim the forged messages by %s stand: %t at %v, want 0", reason, stands, value)
		}
	}
	causes := []string{native.FanoutStopSignNote, native.FanoutStopLossLook, native.FanoutStopHubRefused, native.FanoutStopSettings}
	expect := func(when string, lag float64, known bool, cause string, counts ...float64) {
		t.Helper()
		got := served(t, registry)
		if value, stands := got[of(lagSeries, 5)]; stands != known || value != lag {
			t.Fatalf("%s: the lag stands: %t at %v, want %t at %v", when, stands, value, known, lag)
		}
		if _, stands := got[of(lateSeries, 5)]; stands != known {
			t.Fatalf("%s: the late value stands: %t, want %t", when, stands, known)
		}
		for i, name := range counters {
			if value, stands := got[name]; !stands || value != counts[i] {
				t.Fatalf("%s: %s stands: %t at %v, want %v", when, name, stands, value, counts[i])
			}
		}
		for _, name := range causes {
			value, stands := got[stoppedFor(5, name)]
			if !stands || (value == 1) != (name == cause) {
				t.Fatalf("%s: the cause %s stands: %t at %v, want the cause %q alone at 1", when, name, stands, value, cause)
			}
		}
	}
	expect("before the claim", 0, false, "", 0, 0, 0, 0, 0)

	s := values.Slice(5, log)
	s.Waits(slice.Owing{LogID: "log.loss", Read: known(80, 80), Begins: true, Stopped: native.FanoutStopSettings})
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.Watch(ctx)
	}()
	sampled := func() {
		t.Helper()
		<-log.asked
		clock.AwaitArmedWhere(t, "the sample to end", func(armed []time.Time) bool { return len(armed) == 1 })
	}
	sampled()
	expect("a takeover that waits", 19*3600, true, native.FanoutStopSettings, 0, 0, 0, 0, 0)

	run := &fakeSlice{owing: slice.Owing{LogID: "log.loss", Read: known(90, 90)}, counts: slice.Counts{Copies: 5, Covered: 2, Refused: 3, Ended: 4, SetAside: map[string]int64{"window_full": 6}}}
	s.Runs(run, noPass)
	clock.Advance(15*time.Second - time.Nanosecond)
	select {
	case <-log.asked:
		t.Fatal("a slice was sampled again before 15 seconds")
	default:
	}
	clock.Advance(time.Nanosecond)
	sampled()
	expect("a running slice", 0, true, "", 5, 2, 3, 4, 6)

	s.Stand(native.FanoutStopHubRefused)
	expect("a refused hub", 0, true, native.FanoutStopHubRefused, 5, 2, 3, 4, 6)
	run.err, log.hourlyLog.last, log.hour = context.DeadlineExceeded, 91, 101
	clock.Advance(15 * time.Second)
	sampled()
	expect("a runner that stands for a refused hub and gives no answer", 3600, true, native.FanoutStopHubRefused, 5, 2, 3, 4, 6)

	s.Stand("")
	s.Runs(&fakeSlice{owing: run.owing, counts: slice.Counts{Copies: 1, SetAside: map[string]int64{"window_full": 1}}}, noPass)
	log.err = nats.ErrTimeout
	clock.Advance(15 * time.Second)
	sampled()
	expect("a log that gives no answer", 0, false, "", 6, 2, 3, 4, 7)

	log.err, log.hourlyLog.last = nil, 90
	clock.Advance(15 * time.Second)
	sampled()
	expect("a log that answers again", 0, true, "", 6, 2, 3, 4, 7)
	cancel()
	<-ended
	expect("after the claim", 0, false, "", 6, 2, 3, 4, 7)
}
