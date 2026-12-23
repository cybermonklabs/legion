package envoyload

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// owCommit is the build commit of each fake run the owed-age tests write.
const owCommit = "0123456789abcdef0123456789abcdef01234567"

// owStream is the stream identity of each fake run's messages.
const owStream = "stream-a"

// owReads is the read counter a full build's docs name in the fake runs.
const owReads = "envoy_session_delivery_owed_reads_total"

// owFramedList is a served-series list that holds the gauge and no read counter; owFullList one
// that holds both.
var (
	owFramedList = []byte("# TYPE envoy_session_delivery_owed_oldest_seconds gauge\n# TYPE envoy_session_delivery_outcomes_total counter\n")
	owFullList   = []byte("# TYPE envoy_session_delivery_owed_oldest_seconds gauge\n# TYPE " + owReads + " counter\n")
)

// owScrapeBody is a listener's /metrics answer serving the gauge's live and unresponsive values,
// other at 0, and the read counter by result where reads is not nil.
func owScrapeBody(live, unresponsive float64, reads map[string]float64) string {
	var b strings.Builder
	b.WriteString("# TYPE envoy_session_delivery_owed_oldest_seconds gauge\n")
	fmt.Fprintf(&b, "envoy_session_delivery_owed_oldest_seconds{recipient_state=\"live\"} %v\n", live)
	b.WriteString("envoy_session_delivery_owed_oldest_seconds{recipient_state=\"other\"} 0\n")
	fmt.Fprintf(&b, "envoy_session_delivery_owed_oldest_seconds{recipient_state=\"unresponsive\"} %v\n", unresponsive)
	if reads != nil {
		b.WriteString("# TYPE " + owReads + " counter\n")
		for _, result := range slices.Sorted(maps.Keys(reads)) {
			fmt.Fprintf(&b, "%s{result=%q} %v\n", owReads, result, reads[result])
		}
	}
	return b.String()
}

// owWorld writes one fake run's evidence for the owed-age comparison on a receipt world: the
// listener generations m0a, m1a and m1b, each running from long before the run, and the edge
// listener e0a; the framed build; and the frames, states, gaps, removals and rounds a row adds.
type owWorld struct {
	*rcWorld
	in OwedAgeInput
}

func newOWWorld(t *testing.T) *owWorld {
	t.Helper()
	w := &owWorld{rcWorld: newRCWorld(t, "h-v-counters")}
	w.in.Build = OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList}
	for _, instance := range []string{"m0a", "m1a", "m1b", "e0a"} {
		w.in.Listeners = append(w.in.Listeners, OwedListener{InstanceID: instance, Edge: instance == "e0a", StartedAt: rcAt(-1000)})
	}
	return w
}

// sent adds a frame of the message at seq, stored at stored, that the harness's subscription took
// on session's deliver subject from instance at at, and answers its reply subject.
func (w *owWorld) sent(at float64, instance, session string, seq uint64, stored float64) string {
	subject := w.frame(at, instance, session, seq)
	w.in.Frames = append(w.in.Frames, OwedFrame{SessionID: session, ReplySubject: subject, StreamID: owStream, StreamSeq: seq, StoredAt: rcAt(stored), At: rcAt(at)})
	return subject
}

// state gives session state from from on, to the run's end.
func (w *owWorld) state(session, state string, from float64) {
	w.in.States = append(w.in.States, OwedStateSpan{SessionID: session, State: state, From: rcAt(from)})
}

// round adds a scrape round at at, each listener of served scraped then with its live and
// unresponsive values.
func (w *owWorld) round(at float64, served map[string][2]float64) {
	r := OwedRound{At: rcAt(at)}
	for _, instance := range slices.Sorted(maps.Keys(served)) {
		v := served[instance]
		r.Scrapes = append(r.Scrapes, ListenerScrape{Instance: instance, At: rcAt(at), Status: 200, Body: owScrapeBody(v[0], v[1], nil)})
	}
	w.in.Rounds = append(w.in.Rounds, r)
}

func (w *owWorld) owed() OwedAgeComparison {
	w.t.Helper()
	w.in.Receipts = w.rcWorld.in
	return BuildOwedAge(w.in)
}

// owSamples is c's samples by state and round time in seconds after rcT0.
func owSamples(t *testing.T, c OwedAgeComparison) map[string]OwedAgeSample {
	t.Helper()
	if c.Record == nil {
		t.Fatal("the comparison has no record")
	}
	out := map[string]OwedAgeSample{}
	for _, s := range c.Record.Samples {
		out[fmt.Sprintf("%s@%v", s.State, s.At.Sub(rcT0).Seconds())] = s
	}
	return out
}

// owRange fails unless s is compared with the range [low, high], its ends the messages lowSeq and
// highSeq of relay (0 for none).
func owRange(t *testing.T, name string, s OwedAgeSample, low, high float64, relay string, lowSeq, highSeq uint64) {
	t.Helper()
	seqOf := func(m *OwedMessageRef) uint64 {
		if m == nil {
			return 0
		}
		if relay != "" && deref(m.RelayID) != relay {
			t.Errorf("%s: a range end of relay %s, want %s", name, deref(m.RelayID), relay)
		}
		return m.StreamSeq
	}
	switch {
	case !s.Compared || s.Low == nil || s.High == nil:
		t.Errorf("%s: not compared (%s), want the range [%v, %v]", name, deref(s.Reason), low, high)
	case !owNear(*s.Low, low) || !owNear(*s.High, high) || seqOf(s.LowMessage) != lowSeq || seqOf(s.HighMessage) != highSeq:
		t.Errorf("%s: the range [%v, %v] of messages %d and %d, want [%v, %v] of %d and %d", name, *s.Low, *s.High, seqOf(s.LowMessage), seqOf(s.HighMessage), low, high, lowSeq, highSeq)
	}
}

func owNear(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

// owNotCompared fails unless s is not compared for a reason that names want.
func owNotCompared(t *testing.T, name string, s OwedAgeSample, want string) {
	t.Helper()
	if s.Compared || s.Verdict != owedNotCompared || !strings.Contains(deref(s.Reason), want) {
		t.Errorf("%s: compared %v, verdict %s (%s); want not compared, naming %q", name, s.Compared, s.Verdict, deref(s.Reason), want)
	}
}

// owVerdicts judges h-v-counters from a comparison whose series rows compare final, the served
// value of each state at the final settled scrape, against c's harness values, and whose
// comparison.owed_age is c's.
func owVerdicts(t *testing.T, c OwedAgeComparison, final map[string]float64) (map[string]ClauseVerdict, []SeriesRow) {
	t.Helper()
	var samples []ServedSample
	for _, state := range []string{"live", "unresponsive", "other"} {
		samples = append(samples, ServedSample{Program: cmdListener, InstanceID: "m0a", Series: owedOldestSeries, Labels: map[string]string{owedStateLabel: state},
			Type: "gauge", Value: final[state], Baseline: f64(0), AboveZero: final[state] > 0})
	}
	rows, err := CompareSeries(samples, nil, c.Harness)
	if err != nil {
		t.Fatal(err)
	}
	section, err := c.Section()
	if err != nil {
		t.Fatal(err)
	}
	return fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) { rec.Series, rec.OwedAge = rows, section }), rows
}

// The rule a build's gauge is compared by comes from its served-series list at its commit, and
// the listener's metrics confirm it: a list that holds the read counter the docs name serves the
// full gauge, whose counter a scrape serves; a list that holds the gauge and not that counter, as
// this head's does, serves the framed gauge; a list that cannot be read, holds neither, or that
// the metrics disagree with, or no scrape at all, is not compared, and a build not compared has no
// sample compared, never by the framed rule. The record names the commit, the deciding series,
// which where the metrics disagree is the series of the list they disagree with, and the rule.
func TestTheOwedAgeRuleIsTheOneTheBuildServes(t *testing.T) {
	t.Parallel()
	head, err := os.ReadFile("../../cmd/listener/testdata/served-series.txt")
	if err != nil {
		t.Fatal(err)
	}
	captured := ListenerScrape{Instance: "m0a", At: rcT0, Status: 200, Body: string(capturedFixture(t, headCapture+"/relay-acks/metrics-after-a-received.prom"))}
	gauge := ListenerScrape{Instance: "m0a", At: rcT0, Status: 200, Body: owScrapeBody(0, 0, nil)}
	counted := ListenerScrape{Instance: "m0a", At: rcT0, Status: 200, Body: owScrapeBody(0, 0, map[string]float64{"complete": 1, "incomplete": 0})}
	deadline := 5 * time.Second
	for _, row := range []struct {
		name     string
		build    OwedAgeBuild
		metrics  []ListenerScrape
		rule     string
		deciding string
		reason   string
	}{
		{"this head's list and its captured scrape", OwedAgeBuild{Commit: owCommit, ServedSeries: head}, []ListenerScrape{captured}, OwedRuleFramed, owedOldestSeries, ""},
		{"a list with the gauge alone", OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList, ReadCounter: owReads}, []ListenerScrape{gauge}, OwedRuleFramed, owedOldestSeries, ""},
		{"a list with the read counter the docs name", OwedAgeBuild{Commit: owCommit, ServedSeries: owFullList, ReadCounter: owReads, ReadDeadline: &deadline}, []ListenerScrape{counted}, OwedRuleFull, owReads, ""},
		{"a list that cannot be read", OwedAgeBuild{Commit: owCommit, ServedSeriesError: "the commit holds no such file"}, []ListenerScrape{gauge}, OwedRuleNotCompared, "", "the commit holds no such file"},
		{"a list that does not read", OwedAgeBuild{Commit: owCommit, ServedSeries: []byte("# TYPE envoy_x sideways\n")}, []ListenerScrape{gauge}, OwedRuleNotCompared, "", "does not read"},
		{"a list with neither", OwedAgeBuild{Commit: owCommit, ServedSeries: []byte("# TYPE envoy_x counter\n")}, []ListenerScrape{gauge}, OwedRuleNotCompared, "", "neither"},
		{"a list with the read counter no scrape serves", OwedAgeBuild{Commit: owCommit, ServedSeries: owFullList, ReadCounter: owReads}, []ListenerScrape{gauge}, OwedRuleNotCompared, owReads, "no scrape of a listener serves it"},
		{"a list without the read counter a scrape serves", OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList, ReadCounter: owReads}, []ListenerScrape{counted}, OwedRuleNotCompared, owedOldestSeries, "does not hold the read counter"},
		{"a list with the gauge no scrape serves", OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList}, []ListenerScrape{{Instance: "m0a", At: rcT0, Status: 200, Body: "# TYPE envoy_x counter\nenvoy_x 1\n"}}, OwedRuleNotCompared, owedOldestSeries, "no scrape of a listener serves it"},
		{"a scrape that failed", OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList}, []ListenerScrape{{Instance: "m0a", At: rcT0, Status: 503}}, OwedRuleNotCompared, owedOldestSeries, "answered 503"},
		{"no scrape", OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList}, nil, OwedRuleNotCompared, owedOldestSeries, "no scrape of a listener confirms"},
	} {
		got := ChooseOwedAgeRule(row.build, row.metrics)
		if got.Rule != row.rule || got.Commit != owCommit || deref(got.DecidingSeries) != row.deciding || !strings.Contains(deref(got.Reason), row.reason) {
			t.Errorf("%s: %+v (deciding %q, reason %q), want rule %s by %q naming %q", row.name, got, deref(got.DecidingSeries), deref(got.Reason), row.rule, row.deciding, row.reason)
		}
	}

	w := newOWWorld(t)
	w.in.Build = OwedAgeBuild{Commit: owCommit, ServedSeriesError: "the commit holds no such file"}
	w.start(1, "m0a", "s1", "r1", 9, "none")
	w.sent(2, "m0a", "s1", 10, 0.5)
	w.state("s1", registryLive, 0)
	w.round(6, map[string][2]float64{"m0a": {5.5, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	c := w.owed()
	if c.Record.Build.Rule != OwedRuleNotCompared || len(c.Record.Samples) != 2 {
		t.Fatalf("a build whose list cannot be read: %+v", c.Record)
	}
	for _, s := range c.Record.Samples {
		owNotCompared(t, "a build whose list cannot be read", s, "could not be read")
	}
}

// The framed gauge lies in a range of the messages a running relay sent and has not seen
// completed, each keyed by its relay, session, stream identity and stored sequence across every
// frame of it, and each frame given the relay live in the process whose connection subscribes its
// reply inbox: a done on any of its frames takes it out of the low end, an acknowledgement of any
// of them out of both ends, a removal out of the low end at once while it stays in the high end as
// long as its relay runs, and the relay's end out of both. Each end is widened by 2 seconds; a
// session's messages count under its registry state, a gone session's under unresponsive, and a
// session whose state is unknown leaves the sample not compared.
func TestTheFramedRangeHoldsTheMessagesARunningRelaySentAndDidNotSeeCompleted(t *testing.T) {
	t.Parallel()
	w := newOWWorld(t)
	w.start(1, "m0a", "s1", "r1", 9, "none")
	w.state("s1", registryLive, 0)
	w.sent(2, "m0a", "s1", 10, 0.5)
	w.sent(2.1, "m0a", "s1", 11, 0.6)
	w.forget(5, "m0a", "s1", "r1", 10, 11)
	second := w.sent(8, "m0a", "s1", 10, 0.5)
	w.reply(8.5, "s1", second, 10, "done")
	w.ack(8, 9.5, "m0a", "s1", 10, AckPositive)
	w.in.Removals = append(w.in.Removals, OwedRemoval{StreamID: owStream, StreamSeq: 11, At: rcAt(10.5)})
	w.end(12, "m0a", "s1", "r1", 0)
	w.start(1, "m1a", "s2", "r2", 19, "none")
	w.state("s2", registryUnresponsive, 0)
	w.sent(3, "m1a", "s2", 20, 1)
	w.start(1, "m1b", "s3", "r3", 29, "none")
	w.state("s3", registryGone, 0)
	w.sent(3, "m1b", "s3", 30, 2)
	for _, at := range []float64{6, 9, 10, 11, 13} {
		w.round(at, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	}
	samples := owSamples(t, w.owed())
	owRange(t, "two messages sent, neither answered", samples["live@6"], 5.5, 5.5, "r1", 10, 10)
	owRange(t, "a done on the second frame of 10", samples["live@9"], 8.4, 8.5, "r1", 11, 10)
	owRange(t, "the acknowledgement of 10", samples["live@10"], 9.4, 9.4, "r1", 11, 11)
	owRange(t, "the removal of 11 while its relay runs", samples["live@11"], 0, 10.4, "r1", 0, 11)
	owRange(t, "the relay's end", samples["live@13"], 0, 0, "", 0, 0)
	owRange(t, "an unresponsive session's message, under unresponsive, beside a gone session's younger one", samples["unresponsive@6"], 5, 5, "r2", 20, 20)

	gone := newOWWorld(t)
	gone.start(1, "m1b", "s3", "r3", 29, "none")
	gone.state("s3", registryGone, 0)
	gone.sent(3, "m1b", "s3", 30, 2)
	gone.round(6, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 4}})
	samples = owSamples(t, gone.owed())
	owRange(t, "a gone session's message", samples["unresponsive@6"], 4, 4, "r3", 30, 30)
	owRange(t, "a gone session's message under live", samples["live@6"], 0, 0, "", 0, 0)

	unknown := newOWWorld(t)
	unknown.start(1, "m0a", "s1", "r1", 9, "none")
	unknown.sent(2, "m0a", "s1", 10, 0.5)
	unknown.round(6, map[string][2]float64{"m0a": {5.5, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	samples = owSamples(t, unknown.owed())
	owNotCompared(t, "a session whose state is unknown", samples["live@6"], "registry state")

	moved := newOWWorld(t)
	moved.start(1, "m0a", "s1", "r1", 9, "none")
	moved.state("s1", registryLive, 0)
	moved.sent(2, "m0a", "s1", 10, 0.5)
	moved.end(4, "m0a", "s1", "r1", 0)
	moved.start(5, "m1a", "s1", "r1b", 10, "machine")
	moved.sent(6, "m1a", "s1", 10, 0.5)
	moved.round(3, map[string][2]float64{"m0a": {2.5, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	moved.round(7, map[string][2]float64{"m0a": {0, 0}, "m1a": {6.5, 0}, "m1b": {0, 0}})
	samples = owSamples(t, moved.owed())
	owRange(t, "the message in its first relay", samples["live@3"], 2.5, 2.5, "r1", 10, 10)
	owRange(t, "the same stored message in the relay a move started, in that relay's process", samples["live@7"], 6.5, 6.5, "r1b", 10, 10)

	for _, row := range []struct {
		served float64
		want   string
	}{{3.5, "pass"}, {3.49, "fail"}, {7.5, "pass"}, {7.51, "fail"}} {
		bound := newOWWorld(t)
		bound.start(1, "m0a", "s1", "r1", 9, "none")
		bound.state("s1", registryLive, 0)
		bound.sent(2, "m0a", "s1", 10, 0.5)
		bound.round(6, map[string][2]float64{"m0a": {row.served, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
		if s := owSamples(t, bound.owed())["live@6"]; s.Verdict != row.want {
			t.Errorf("%v served against [5.5, 5.5]: %s (%s), want %s", row.served, s.Verdict, deref(s.Reason), row.want)
		}
	}
}

// After a gap in the harness's subscription, a gap of one session's own subscription on its
// deliver subject, which the driver's close of its connection makes, or a reconnect of a listener's
// connection, no sample is compared while a relay that ran during it has not ended, a session's gap
// reaching only its own session's relays and a reconnect only its own listener's; a sample before
// the gap is, since it counts no frame the gap missed. A done that answers a frame the
// subscription did not take, or an acknowledgement the tap cannot join, leaves its session's
// messages unknown from then on while its relay runs. The relay a session's next registration
// started from its gap's start on ran during none of it: the session registers only once its next
// connection subscribed.
func TestNoSampleIsComparedWhileARelayThatRanDuringAGapRuns(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *owWorld {
		w := newOWWorld(t)
		w.start(1, "m0a", "s1", "r1", 9, "none")
		w.state("s1", registryLive, 0)
		w.sent(2, "m0a", "s1", 10, 0.5)
		w.end(12, "m0a", "s1", "r1", 0)
		for _, at := range []float64{6, 13} {
			w.round(at, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
		}
		return w
	}
	for _, row := range []struct {
		name   string
		change func(w *owWorld)
		want   string
	}{
		{"a gap of the subscription", func(w *owWorld) {
			w.in.Gaps = []OwedGap{{From: rcAt(3), To: rcAt(4), Cause: "a slow-consumer advisory"}}
		}, "a gap of the harness's subscription"},
		{"a reconnect of the relay's own listener", func(w *owWorld) {
			w.in.Gaps = []OwedGap{{Instance: "m0a", From: rcAt(3), To: rcAt(4), Cause: "a reconnect"}}
		}, "the connection of m0a"},
		{"a done to a frame the subscription did not take", func(w *owWorld) {
			w.reply(5, "s1", rcReplyInbox("m0a")+".s1.UNSEEN", 10, "done")
		}, "did not take"},
		{"an acknowledgement the tap cannot join", func(w *owWorld) {
			w.ack(4, 5, "m0a", "s1", 10, AckPositive)
			w.rcWorld.in.Deliveries = nil
		}, "joins no pulled delivery"},
		{"a gap of the relay's own session's subscription", func(w *owWorld) {
			w.in.Gaps = []OwedGap{{Session: "s1", From: rcAt(3), To: rcAt(4), Cause: "the stop of s1"}}
		}, "the subscription of s1 on its deliver subject"},
	} {
		w := setup(t)
		row.change(w)
		samples := owSamples(t, w.owed())
		owNotCompared(t, row.name, samples["live@6"], row.want)
		owNotCompared(t, row.name, samples["unresponsive@6"], row.want)
		owRange(t, row.name+", once the relay ended", samples["live@13"], 0, 0, "", 0, 0)
	}
	w := setup(t)
	w.in.Gaps = []OwedGap{{Instance: "m1a", From: rcAt(3), To: rcAt(4), Cause: "a reconnect"}}
	owRange(t, "a reconnect of another listener", owSamples(t, w.owed())["live@6"], 5.5, 5.5, "r1", 10, 10)
	w = setup(t)
	w.in.Gaps = []OwedGap{{Session: "s2", From: rcAt(3), To: rcAt(4), Cause: "the stop of s2"}}
	owRange(t, "a gap of another session's subscription", owSamples(t, w.owed())["live@6"], 5.5, 5.5, "r1", 10, 10)

	// s1 stops at 3, its relay r0 ends at 3.2, and it starts again: its registration starts r1 at
	// 3.5, before the registration's answer at 4 that ends the gap.
	restarted := newOWWorld(t)
	restarted.start(1, "m0a", "s1", "r0", 9, "none")
	restarted.end(3.2, "m0a", "s1", "r0", 0)
	restarted.start(3.5, "m0a", "s1", "r1", 9, "none")
	restarted.state("s1", registryLive, 0)
	restarted.sent(4.5, "m0a", "s1", 10, 0.5)
	restarted.in.Gaps = []OwedGap{{Session: "s1", From: rcAt(3), To: rcAt(4), Cause: "the stop of s1"}}
	restarted.round(2, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	restarted.round(3.1, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	restarted.round(6, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	samples := owSamples(t, restarted.owed())
	owRange(t, "before the gap", samples["live@2"], 0, 0, "", 0, 0)
	owNotCompared(t, "while the stopped session's relay runs", samples["live@3.1"], "relay r0 of s1")
	owRange(t, "the relay the session's next registration started", samples["live@6"], 5.5, 5.5, "r1", 10, 10)
	restarted.in.Gaps[0].ConnectionLoss = true
	restarted.in.Gaps[0].Cause = "a subscription dropped frames"
	owNotCompared(t, "a registration relay during a loss gap", owSamples(t, restarted.owed())["live@6"], "relay r1 of s1")
	restarted.end(7, "m0a", "s1", "r1", 0)
	restarted.round(8, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	owRange(t, "after every relay during the loss ended", owSamples(t, restarted.owed())["live@8"], 0, 0, "", 0, 0)
}

// A frame no transcript of its session gives a reply subject, as an absent session's, is given
// the one relay of its session live at any listener when it arrived. Where two are, or none, the
// session's messages are not known whole from then on while its relay runs.
func TestAFrameWithNoReplySubjectJoinsItsSessionsOneLiveRelay(t *testing.T) {
	t.Parallel()
	world := func(t *testing.T, frameAt float64) *owWorld {
		w := newOWWorld(t)
		w.start(1, "m0a", "s1", "r1", 9, "none")
		w.state("s1", registryLive, 0)
		w.in.Frames = append(w.in.Frames, OwedFrame{SessionID: "s1", StreamID: owStream, StreamSeq: 10, StoredAt: rcAt(0.5), Delivered: 1, At: rcAt(frameAt)})
		w.round(6, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
		return w
	}
	owRange(t, "the session's one live relay", owSamples(t, world(t, 2).owed())["live@6"], 5.5, 5.5, "r1", 10, 10)
	two := world(t, 2)
	two.start(1.5, "m1a", "s1", "r2", 9, "none")
	owNotCompared(t, "two relays of the session live", owSamples(t, two.owed())["live@6"], "2 relays of the session live then")
	owNotCompared(t, "no relay of the session live", owSamples(t, world(t, 0.5).owed())["live@6"], "0 relays of the session live then")
}

// The served value is the maximum across the listener processes that have not ended: the edge
// listener's value is left out and listed uncounted, a process that ended is neither taken nor
// owes anything after its end, and a process that has not ended with no scrape leaves the sample
// not compared.
func TestTheOwedAgeIsTheMaximumOfTheListenersThatHaveNotEnded(t *testing.T) {
	t.Parallel()
	w := newOWWorld(t)
	w.start(1, "m0a", "s1", "r1", 9, "none")
	w.state("s1", registryLive, 0)
	w.sent(2, "m0a", "s1", 10, 0.5)
	w.start(1, "m1b", "s4", "r4", 39, "none")
	w.state("s4", registryLive, 0)
	w.sent(2, "m1b", "s4", 40, 0.1)
	for i, p := range w.rcWorld.in.Processes {
		if p.InstanceID == "m1b" {
			w.rcWorld.in.Processes[i].KilledAt = new(rcAt(4))
		}
	}
	for i, l := range w.in.Listeners {
		if l.InstanceID == "m1b" {
			w.in.Listeners[i].EndedAt = new(rcAt(4))
		}
	}
	w.round(3, map[string][2]float64{"m0a": {2.5, 0}, "m1a": {0, 0}, "m1b": {2.9, 0}, "e0a": {50, 50}})
	w.round(6, map[string][2]float64{"m0a": {5.5, 0}, "m1a": {1, 0}, "m1b": {90, 0}, "e0a": {100, 100}})
	w.round(7, map[string][2]float64{"m0a": {6.5, 0}, "e0a": {0, 0}})
	samples := owSamples(t, w.owed())
	owRange(t, "before m1b ended", samples["live@3"], 2.9, 2.9, "r4", 40, 40)
	if s := samples["live@3"]; s.Served == nil || *s.Served != 2.9 || s.Verdict != "pass" {
		t.Errorf("before m1b ended the maximum is %v (%s), want m1b's 2.9, the edge listener's 50 left out", s.Served, s.Verdict)
	}
	s := samples["live@6"]
	owRange(t, "after m1b ended", s, 5.5, 5.5, "r1", 10, 10)
	if s.Served == nil || *s.Served != 5.5 || s.Verdict != "pass" {
		t.Errorf("after m1b ended the maximum is %v (%s), want m0a's 5.5", s.Served, s.Verdict)
	}
	for _, p := range s.Processes {
		if p.InstanceID == "m1b" || p.Edge && (p.Counted || p.Value == nil || *p.Value != 100) || !p.Edge && !p.Counted {
			t.Errorf("the sample lists %+v: an ended process is not listed, the edge listener's value is listed uncounted", p)
		}
	}
	owNotCompared(t, "m1a, which has not ended, not scraped", samples["live@7"], "no scrape of m1a")
}

// The full gauge is compared only where the build's docs give the read's deadline D: a sample S1,
// with S0 the sample before it, is compared where each listener that has not ended counted at least
// one complete read and no incomplete read between them, and the harness's oldest owed message of
// the state was one message from S0 less D through S1, with no session that owed a message
// changing its registry state then; there the gauge is that message's age at S1 within 2 seconds.
// A gone session adds nothing, and the edge listener needs no read counter.
func TestTheFullGaugeIsComparedOnlyInAWindowInWhichItsMessageDidNotChange(t *testing.T) {
	t.Parallel()
	deadline := 5 * time.Second
	type scrape struct {
		live, unresponsive   float64
		complete, incomplete float64
	}
	run := func(t *testing.T, d *time.Duration, change func(in *OwedAgeInput), rounds map[float64]scrape) map[string]OwedAgeSample {
		t.Helper()
		in := OwedAgeInput{Build: OwedAgeBuild{Commit: owCommit, ServedSeries: owFullList, ReadCounter: owReads, ReadDeadline: d},
			Listeners: []OwedListener{{InstanceID: "m0a", StartedAt: rcAt(-1000)}, {InstanceID: "e0a", Edge: true, StartedAt: rcAt(-1000)}},
			States: []OwedStateSpan{{SessionID: "u1", State: registryUnresponsive, From: rcAt(0)}, {SessionID: "l1", State: registryLive, From: rcAt(0)},
				{SessionID: "g1", State: registryGone, From: rcAt(0)}},
			Owed: []OwedInterval{{SessionID: "u1", StreamID: owStream, StreamSeq: 1, StoredAt: rcAt(1), From: rcAt(1)},
				{SessionID: "l1", StreamID: owStream, StreamSeq: 2, StoredAt: rcAt(2), From: rcAt(2)},
				{SessionID: "g1", StreamID: owStream, StreamSeq: 3, StoredAt: rcAt(0), From: rcAt(0)}}}
		for _, at := range slices.Sorted(maps.Keys(rounds)) {
			s := rounds[at]
			in.Rounds = append(in.Rounds, OwedRound{At: rcAt(at), Scrapes: []ListenerScrape{
				{Instance: "m0a", At: rcAt(at), Status: 200, Body: owScrapeBody(s.live, s.unresponsive, map[string]float64{"complete": s.complete, "incomplete": s.incomplete})},
				{Instance: "e0a", At: rcAt(at), Status: 200, Body: owScrapeBody(0, 0, nil)}}})
		}
		if change != nil {
			change(&in)
		}
		return owSamples(t, BuildOwedAge(in))
	}
	steady := map[float64]scrape{10: {8, 9, 1, 0}, 20: {18, 19, 2, 0}}
	samples := run(t, &deadline, nil, steady)
	owNotCompared(t, "the first sample", samples["live@10"], "no sample before it")
	for state, age := range map[string]float64{"live": 18, "unresponsive": 19} {
		s := samples[state+"@20"]
		if !s.Compared || s.Verdict != "pass" || s.Expected == nil || !owNear(*s.Low, age) || !owNear(*s.High, age) || s.Expected.RelayID != nil {
			t.Errorf("the %s sample in a steady window: %+v (%s), want its oldest owed message at %v", state, s, deref(s.Reason), age)
		}
	}
	if s := run(t, &deadline, nil, map[float64]scrape{10: {8, 9, 1, 0}, 20: {21, 19, 2, 0}})["live@20"]; s.Verdict != "fail" {
		t.Errorf("a gauge 3 s off the expected age reads %s (%s), want fail", s.Verdict, deref(s.Reason))
	}
	for _, row := range []struct {
		name   string
		d      *time.Duration
		change func(in *OwedAgeInput)
		rounds map[float64]scrape
		want   string
	}{
		{"no read deadline in the docs", nil, nil, steady, "no read deadline"},
		{"an incomplete read between the samples", &deadline, nil, map[float64]scrape{10: {8, 9, 1, 0}, 20: {18, 19, 2, 1}}, "incomplete reads"},
		{"no complete read between the samples", &deadline, nil, map[float64]scrape{10: {8, 9, 1, 0}, 20: {18, 19, 1, 0}}, "no complete read"},
		{"no read counter in the sample before", &deadline, func(in *OwedAgeInput) {
			in.Rounds[0].Scrapes[0].Body = owScrapeBody(8, 9, nil)
		}, steady, "no read counter of each result"},
		{"a session owing a message changed its state inside the window", &deadline, func(in *OwedAgeInput) {
			in.States[1].To = new(rcAt(18))
			in.States = append(in.States, OwedStateSpan{SessionID: "l1", State: registryUnresponsive, From: rcAt(18)})
		}, steady, "changed its registry state"},
	} {
		for _, state := range []string{"live", "unresponsive"} {
			owNotCompared(t, row.name, run(t, row.d, row.change, row.rounds)[state+"@20"], row.want)
		}
	}
	changed := run(t, &deadline, func(in *OwedAgeInput) {
		in.Owed = append(in.Owed, OwedInterval{SessionID: "l1", StreamID: owStream, StreamSeq: 4, StoredAt: rcAt(1.5), From: rcAt(1.5), To: new(rcAt(16))})
	}, steady)
	owNotCompared(t, "a live message completed inside the window", changed["live@20"], "changed at")
	if s := changed["unresponsive@20"]; s.Verdict != "pass" {
		t.Errorf("the unresponsive sample beside it reads %s (%s), want pass", s.Verdict, deref(s.Reason))
	}
	if s := run(t, &deadline, func(in *OwedAgeInput) {
		in.Owed = append(in.Owed, OwedInterval{SessionID: "l1", StreamID: owStream, StreamSeq: 4, StoredAt: rcAt(1.5), From: rcAt(1.5), To: new(rcAt(4))})
	}, steady)["live@20"]; s.Verdict != "pass" {
		t.Errorf("a live message completed before S0 less D reads %s (%s), want pass", s.Verdict, deref(s.Reason))
	}
}

// owKept is a run in which a live session and an unresponsive one each owe a message they never
// answer, and a round at each of ats serves their exact ages plus shift.
func owKept(t *testing.T, ats []float64, shift float64) *owWorld {
	t.Helper()
	w := newOWWorld(t)
	w.start(1, "m0a", "kept-live", "rl", 9, "none")
	w.state("kept-live", registryLive, 0)
	w.sent(1.5, "m0a", "kept-live", 10, 0.5)
	w.start(1, "m1a", "kept-unresponsive", "ru", 19, "none")
	w.state("kept-unresponsive", registryUnresponsive, 0)
	w.sent(1.6, "m1a", "kept-unresponsive", 20, 0.7)
	for _, at := range ats {
		w.round(at, map[string][2]float64{"m0a": {at - 0.5 + shift, 0}, "m1a": {0, at - 0.7 + shift}, "m1b": {0, 0}})
	}
	return w
}

// h-v-counters needs at least 5 compared samples of each of live and unresponsive, each with a
// nonzero expected age and both ends of its framed range one message, and counters.owed-age fails
// below it: zero against zero is no evidence, and nor is a range whose ends are two messages. A
// compared sample outside its range fails the clause, and the gauge's row compares the sample its
// verdict rests on.
func TestHVCountersNeedsFiveNonzeroSamplesOfEachState(t *testing.T) {
	t.Parallel()
	final := map[string]float64{}
	verdicts, rows := owVerdicts(t, owKept(t, []float64{2, 3, 4, 5, 6}, 0).owed(), final)
	if v := verdicts[owedAgeClause]; v.Status != ClausePass {
		t.Errorf("5 samples of each state: %s (%s), want pass", v.Status, v.Detail)
	}
	for _, r := range rows {
		if r.Class != ClassOwedAge || r.Verdict != RowPass || r.Tolerance.Kind != ToleranceSeconds {
			t.Errorf("the row %s: class %s, verdict %s (%s), tolerance %s; want owed-age, pass, seconds", r.name(), r.Class, r.Verdict, deref(r.Reason), r.Tolerance.Kind)
		}
	}
	verdicts, _ = owVerdicts(t, owKept(t, []float64{2, 3, 4, 5}, 0).owed(), final)
	if v := verdicts[owedAgeClause]; v.Status != ClauseFail || !strings.Contains(v.Detail, "insufficient evidence: 4 compared samples of live") {
		t.Errorf("4 samples of each state: %s (%s), want a fail naming the 4", v.Status, v.Detail)
	}

	zero := newOWWorld(t)
	for at := 2.0; at < 12; at++ {
		zero.round(at, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
	}
	verdicts, _ = owVerdicts(t, zero.owed(), final)
	if v := verdicts[owedAgeClause]; v.Status != ClauseFail || !strings.Contains(v.Detail, "0 compared samples") {
		t.Errorf("10 samples of zero against zero: %s (%s), want a fail", v.Status, v.Detail)
	}

	// An older message whose done was sent and whose acknowledgement was not seen holds the high
	// end of each live sample while the never-answered one holds the low end.
	split := owKept(t, []float64{2, 3, 4, 5, 6}, 0)
	subject := split.sent(1.55, "m0a", "kept-live", 11, 0.2)
	split.reply(1.56, "kept-live", subject, 11, "done")
	c := split.owed()
	if n := c.Record.Counts[registryLive]; n.Qualifying != 0 || n.Compared != 5 {
		t.Errorf("live samples whose ends are two messages count %+v, want 5 compared and none toward the minimum", n)
	}
	verdicts, _ = owVerdicts(t, c, final)
	if v := verdicts[owedAgeClause]; v.Status != ClauseFail || !strings.Contains(v.Detail, "0 compared samples of live") {
		t.Errorf("live samples whose ends are two messages: %s (%s), want a fail naming 0 of live", v.Status, v.Detail)
	}

	late := owKept(t, []float64{2, 3, 4, 5, 6, 7}, 0)
	late.in.Rounds[3].Scrapes[0].Body = owScrapeBody(9, 0, nil)
	verdicts, rows = owVerdicts(t, late.owed(), final)
	if v := verdicts[owedAgeClause]; v.Status != ClauseFail || !strings.Contains(v.Detail, "above the high end") {
		t.Errorf("a sample 4.5 s above its range: %s (%s), want fail", v.Status, v.Detail)
	}
	for _, r := range rows {
		if r.Labels[owedStateLabel] == registryLive && (r.Verdict != RowFail || r.ProgramValue == nil || *r.ProgramValue != 9 || deref64(r.HarnessLower) != 4.5) {
			t.Errorf("the live row: %s (%s), program %v, lower %v; want the failing sample's 9 against 4.5", r.Verdict, deref(r.Reason), deref64(r.ProgramValue), deref64(r.HarnessLower))
		}
	}
}

// The events whose makers close a session's own subscription on its deliver subject, by how long
// the gap rule may then leave samples out: a stop of the maker's own session leaves them out while
// that session's relay runs, which the maker's work and the relay's end bound by twice the settle
// bound; a move, a reconnect, a server's kill and a stored fault that pauses a session leave them
// out while a relay that ran during the gap runs, which may be to the run's end.
var (
	owedScheduleStops    = []string{forgetThenCompleteEvent, "clean_stop", "new_delivery_epoch"}
	owedScheduleToTheEnd = []string{"kill_delivering_replica", "rolling_restart", "reconnect_all", "reconnect", resumeSessionEvent,
		plantUnrelayedAtBindEvent, "kill_nats_server", "role_holder_kill", "paused_former_holder", "expired_or_restored_stream"}
)

// owedScheduleSamples is how many of the observer's 10-second rounds the schedule of rf leaves a
// sample of each recipient state in that the gap rule lets the oldest owed age compare, by state
// (COUNTERS.md, "The oldest owed age"). The rounds run from the first phase's start to the last
// phase's end. A live sample needs the live recipient keep_owed_recipient keeps with messages owed
// to it, from its event on, and an unresponsive one the recipient it keeps with state unresponsive,
// from its live window (the build's ENVOY_SESSION_LIVE_WINDOW, 5 minutes by default) and its first
// owed message on, the first of sends_unresponsive and fanout_unresponsive where it starts with
// none, until its gone horizon (ENVOY_SESSION_GONE_HORIZON), at which the reaper deletes it; before
// its live window its own messages count as live. A round is left out from each event that closes
// a session's subscription for as long as owedScheduleStops and owedScheduleToTheEnd say.
func owedScheduleSamples(t *testing.T, rf *RunFile) map[string]int {
	t.Helper()
	duration := func(what, s string) time.Duration {
		t.Helper()
		d, err := time.ParseDuration(cmp.Or(s, "0s"))
		if err != nil {
			t.Fatalf("%s %q: %v", what, s, err)
		}
		return d
	}
	live, horizon := contracts.SessionLiveWindow, time.Duration(0)
	for _, b := range rf.Builds {
		if b.Program != programListener {
			continue
		}
		if s, ok := b.Settings["ENVOY_SESSION_LIVE_WINDOW"]; ok {
			live = duration("ENVOY_SESSION_LIVE_WINDOW", s)
		}
		if s, ok := b.Settings["ENVOY_SESSION_GONE_HORIZON"]; ok {
			horizon = duration("ENVOY_SESSION_GONE_HORIZON", s)
		}
	}
	bound := duration("settle.bound", rf.Settle.Bound)
	type span struct{ from, to time.Duration }
	type timed struct {
		at time.Duration
		PhaseEvent
	}
	var events []timed
	var start time.Duration
	for _, p := range rf.Phases {
		for _, e := range p.Events {
			events = append(events, timed{start + duration("the event "+e.Event+"'s at", e.At), e})
		}
		// A stored fault acts from its phase's measured window on, which the phase's start
		// precedes.
		if p.Fault != nil {
			events = append(events, timed{start, PhaseEvent{Event: p.Fault.Fault}})
		}
		start += duration("a ramp", p.Ramp) + duration("a duration", p.Duration)
	}
	end := start
	var excluded []span
	owes := map[string][]span{}
	for _, e := range events {
		switch {
		case slices.Contains(owedScheduleStops, e.Event):
			excluded = append(excluded, span{e.at, e.at + 2*bound})
		case slices.Contains(owedScheduleToTheEnd, e.Event):
			excluded = append(excluded, span{e.at, end})
		case e.Event != keepOwedRecipientEvent:
		case eventString(e.Params, "state") == registryLive:
			owes[registryLive] = append(owes[registryLive], span{e.at, end})
		default:
			messages, err := eventCount(e.Params, "messages", 3)
			if err != nil {
				t.Fatal(err)
			}
			gone := end
			if horizon > 0 {
				gone = min(end, e.at+horizon)
			}
			first := time.Duration(-1)
			if messages > 0 {
				first = e.at
				owes[registryLive] = append(owes[registryLive], span{e.at, e.at + live})
			}
			for _, later := range events {
				if (later.Event == sendsUnresponsiveEvent || later.Event == fanoutUnresponsiveEvent) && later.at > e.at && (first < 0 || later.at < first) {
					first = later.at
				}
			}
			if first >= 0 {
				owes[registryUnresponsive] = append(owes[registryUnresponsive], span{max(e.at+live, first), gone})
			}
		}
	}
	counts := map[string]int{}
	for _, state := range owedStates {
		for at := time.Duration(0); at < end; at += countersRoundInterval {
			inside := func(s span) bool { return at > s.from && at < s.to }
			if slices.ContainsFunc(owes[state], inside) && !slices.ContainsFunc(excluded, func(s span) bool { return at >= s.from && at <= s.to }) {
				counts[state]++
			}
		}
	}
	return counts
}

// The schedule of h-v-counters, and of each control that repeats it, leaves at least 5 rounds in
// which the oldest owed age can compare a sample of each of live and unresponsive: the kept
// recipients owe their messages then, the unresponsive one has not reached its gone horizon, and
// no event that closes a session's subscription leaves the round out under the gap rule. A
// schedule that reaps the unresponsive recipient too soon, keeps the live one too late, or moves
// every session early leaves fewer, and is named.
func TestEachCountersScheduleLeavesFiveOwedSamplesOfEachState(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(countersControlBases[0].controls)
	if err != nil {
		t.Fatal(err)
	}
	files = append([]string{countersControlBases[0].base}, files...)
	for _, file := range files {
		counts := owedScheduleSamples(t, readCommittedRun(t, file))
		for _, state := range owedStates {
			if counts[state] < owedMinimum {
				t.Errorf("%s leaves %d rounds in which a %s sample can be compared, want at least %d", file, counts[state], state, owedMinimum)
			}
		}
		t.Logf("%s: %v", file, counts)
	}
	for name, change := range map[string]func(rf *RunFile){
		"a gone horizon that reaps the unresponsive recipient 15 seconds after its first owed message": func(rf *RunFile) {
			rf.Builds[0].Settings = map[string]string{"ENVOY_SESSION_GONE_HORIZON": "5m20s"}
		},
		"a live recipient kept 30 seconds before the end": func(rf *RunFile) {
			for i, e := range rf.Phases[1].Events {
				if e.Event == keepOwedRecipientEvent {
					rf.Phases[1].Events[i].At = "10m30s"
				}
			}
		},
		"every session moved as the second phase starts": func(rf *RunFile) {
			rf.Phases[1].Events = append(rf.Phases[1].Events, PhaseEvent{Event: "reconnect_all", At: "0s"})
		},
	} {
		rf := readCommittedRun(t, countersControlBases[0].base)
		change(rf)
		counts := owedScheduleSamples(t, rf)
		if counts[registryLive] >= owedMinimum && counts[registryUnresponsive] >= owedMinimum {
			t.Errorf("%s leaves %v rounds of each state, want fewer than %d of one", name, counts, owedMinimum)
		}
	}
}

// The control adds 30 seconds to the gauge on the path the build's rule selects: its record shows
// compared samples with a message owed that the change moved, and counters.owed-age fails with
// counters.series; a run of the control that moved no compared sample is incomplete, so the
// control fails as a control.
func TestTheOwedAgeControlMustMoveAComparedNonzeroSample(t *testing.T) {
	t.Parallel()
	moved := owKept(t, []float64{2, 3, 4, 5, 6}, 30)
	moved.rcWorld.in.Controls = []string{owedAgeControl}
	c := moved.owed()
	if n := len(slices.DeleteFunc(slices.Clone(c.Record.Samples), func(s OwedAgeSample) bool { return !s.moved() })); n != 10 {
		t.Errorf("%d samples moved, want each of the 10", n)
	}
	verdicts, _ := owVerdicts(t, c, map[string]float64{})
	for _, clause := range []string{owedAgeClause, "counters.series"} {
		if v := verdicts[clause]; v.Status != ClauseFail {
			t.Errorf("the control that moved its samples: %s reads %s (%s), want fail", clause, v.Status, v.Detail)
		}
	}
	for name, w := range map[string]*owWorld{"its samples unmoved": owKept(t, []float64{2, 3, 4, 5, 6}, 0), "nothing owed": newOWWorld(t)} {
		w.rcWorld.in.Controls = []string{owedAgeControl}
		if len(w.in.Rounds) == 0 {
			w.round(2, map[string][2]float64{"m0a": {0, 0}, "m1a": {0, 0}, "m1b": {0, 0}})
		}
		verdicts, _ := owVerdicts(t, w.owed(), map[string]float64{})
		if v := verdicts[owedAgeClause]; v.Status != ClauseIncomplete || !strings.Contains(v.Detail, "moved no compared sample") {
			t.Errorf("the control with %s: %s (%s), want incomplete", name, v.Status, v.Detail)
		}
	}
}

// headOwedFrames is the frames of a captured session transcript, as the subscription on its
// deliver subject took them: each with its reply subject, stream identity, stored sequence and
// stored time.
func headOwedFrames(t *testing.T, rel, session string) []OwedFrame {
	t.Helper()
	var frames []OwedFrame
	for line := range strings.Lines(string(capturedFixture(t, rel))) {
		var e struct {
			At        time.Time `json:"at"`
			Event     string    `json:"event"`
			Reply     string    `json:"reply"`
			StreamID  string    `json:"stream_id"`
			StreamSeq uint64    `json:"stream_seq"`
			StoredAt  time.Time `json:"stored_at"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if e.Event == "frame" {
			frames = append(frames, OwedFrame{SessionID: session, ReplySubject: e.Reply, StreamID: e.StreamID, StreamSeq: e.StreamSeq, StoredAt: e.StoredAt, At: e.At})
		}
	}
	return frames
}

// The head capture's relay-acks/ gives real cases on listener-0: cap-ack-received's one message,
// answered received alone, is both ends of the range while its relay runs and nothing after its
// relay end, where the captured scrape after it serves 0; cap-ack-done's message, answered done,
// leaves the low end at once and holds the high end before its acknowledgement; and
// cap-ack-eleven's first message, framed again in the same relay after its forget, is one message
// across both frames, aged from its stored time, both ends of the range until the done on its
// second frame and the high end after it.
func TestTheOwedAgeRangeOfTheHeadCapture(t *testing.T) {
	t.Parallel()
	receipts := headAckInput(t)
	in := OwedAgeInput{Receipts: receipts, Build: OwedAgeBuild{Commit: owCommit, ServedSeries: owFramedList},
		Listeners: []OwedListener{{InstanceID: "m0a", StartedAt: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}}}
	for _, name := range headAckCases {
		session := "cap-ack-" + strings.TrimPrefix(name, "a-")
		in.Frames = append(in.Frames, headOwedFrames(t, headCapture+"/relay-acks/sessions/"+name+".jsonl", session)...)
		in.States = append(in.States, OwedStateSpan{SessionID: session, State: registryLive, From: time.Date(2026, 12, 12, 8, 37, 0, 0, time.UTC)})
	}
	at := func(clock string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339Nano, "2026-12-12T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	stored := func(clock string, t0 time.Time) float64 { return t0.Sub(at(clock)).Seconds() }
	cases := []struct {
		name      string
		at        time.Time
		low, high float64
		lowSeq    uint64
		highSeq   uint64
	}{
		{"cap-ack-done after its done, before its acknowledgement", at("08:37:18"), 0, stored("08:37:17.311571924", at("08:37:18")), 0, 69},
		{"cap-ack-received while its relay runs", at("08:37:23"), stored("08:37:22.074390776", at("08:37:23")), stored("08:37:22.074390776", at("08:37:23")), 71, 71},
		{"cap-ack-eleven before its forget's frames are answered", at("08:38:12"), stored("08:38:08.165881107", at("08:38:12")), stored("08:38:08.165881107", at("08:38:12")), 81, 81},
		{"cap-ack-eleven after the done on the second frame of each", at("08:38:14"), 0, stored("08:38:08.165881107", at("08:38:14")), 0, 81},
	}
	for _, c := range cases {
		in.Rounds = append(in.Rounds, OwedRound{At: c.at, Scrapes: []ListenerScrape{{Instance: "m0a", At: c.at, Status: 200, Body: owScrapeBody(c.low, 0, nil)}}})
	}
	before, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(capturedFixture(t, headCapture+"/relay-acks/metrics-after-a-received.clock-before.txt"))))
	if err != nil {
		t.Fatal(err)
	}
	in.Rounds = append(in.Rounds, OwedRound{At: before, Scrapes: []ListenerScrape{{Instance: "m0a", At: before, Status: 200,
		Body: string(capturedFixture(t, headCapture+"/relay-acks/metrics-after-a-received.prom"))}}})
	got := BuildOwedAge(in)
	if got.Record.Build.Rule != OwedRuleFramed {
		t.Fatalf("the rule %s (%s), want framed", got.Record.Build.Rule, deref(got.Record.Build.Reason))
	}
	byAt := map[time.Time]OwedAgeSample{}
	for _, s := range got.Record.Samples {
		if s.State == registryLive {
			byAt[s.At] = s
		}
	}
	for _, c := range cases {
		s := byAt[c.at]
		owRange(t, c.name, s, c.low, c.high, "", c.lowSeq, c.highSeq)
		if s.Verdict != "pass" {
			t.Errorf("%s: %s (%s), want pass", c.name, s.Verdict, deref(s.Reason))
		}
	}
	if s := byAt[cases[1].at]; !s.qualifies() || deref(s.LowMessage.RelayID) != "i3POmCF253Gg42efEeuF9N" {
		t.Errorf("cap-ack-received's sample counts %v toward the minimum, its relay %s; want counted, its relay i3POmCF253Gg42efEeuF9N", s.qualifies(), deref(s.LowMessage.RelayID))
	}
	s := byAt[before]
	owRange(t, "the captured scrape after cap-ack-received's relay end", s, 0, 0, "", 0, 0)
	if s.Served == nil || *s.Served != 0 || s.Verdict != "pass" || s.qualifies() {
		t.Errorf("the captured scrape: served %v, %s, counted %v; want 0, pass, and no evidence", deref64(s.Served), s.Verdict, s.qualifies())
	}
}

// The comparison record's owed_age holds each sample with its time, state, rule, range ends and
// their messages or the expected message, served value, verdict and reason, and the build's rule
// with its commit and deciding series: it validates against comparison-v1 and reads back; a
// record with no such comparison writes it null; a compared sample with no served value, a sample
// not compared that keeps a range, or a build not compared that says nothing does not validate.
func TestTheOwedAgeRecordFollowsComparisonV1(t *testing.T) {
	t.Parallel()
	c := owKept(t, []float64{2, 3}, 0).owed()
	section, err := c.Section()
	if err != nil {
		t.Fatal(err)
	}
	rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
	if empty, err := rec.Extension(); err != nil || empty["owed_age"] != nil || comparisonSchemaError(t, "", empty) != nil {
		t.Fatalf("a record with no owed-age comparison writes %v (%v)", empty["owed_age"], err)
	}
	rec.OwedAge = section
	ext, err := rec.Extension()
	if err != nil {
		t.Fatal(err)
	}
	if err := comparisonSchemaError(t, "", ext); err != nil {
		t.Fatalf("the record violates comparison-v1: %v", err)
	}
	parsed, err := ParseComparison(ext)
	if err != nil {
		t.Fatal(err)
	}
	if r, why := owedAgeOf(parsed); r == nil || len(r.Samples) != 4 || r.Build.Commit != owCommit || r.Counts[registryLive].Qualifying != 2 {
		t.Errorf("the section reads back as %+v (%s)", r, why)
	}
	for _, row := range []struct {
		name   string
		change func(m map[string]any)
	}{
		{"no owed_age", func(m map[string]any) { delete(m, "owed_age") }},
		{"a compared sample with no served value", func(m map[string]any) {
			m["owed_age"].(map[string]any)["samples"].([]any)[0].(map[string]any)["served"] = nil
		}},
		{"a sample not compared that keeps its range", func(m map[string]any) {
			s := m["owed_age"].(map[string]any)["samples"].([]any)[0].(map[string]any)
			s["compared"], s["verdict"], s["reason"] = false, "not_compared", "why"
		}},
		{"a sample of no recipient state", func(m map[string]any) {
			m["owed_age"].(map[string]any)["samples"].([]any)[0].(map[string]any)["state"] = "other"
		}},
		{"a build not compared that says nothing", func(m map[string]any) {
			b := m["owed_age"].(map[string]any)["build"].(map[string]any)
			b["rule"], b["reason"] = "not_compared", nil
		}},
		{"an edge listener counted", func(m map[string]any) {
			p := m["owed_age"].(map[string]any)["samples"].([]any)[0].(map[string]any)["processes"].([]any)[0].(map[string]any)
			p["edge"], p["counted"] = true, true
		}},
	} {
		if err := comparisonSchemaError(t, "", changedRecord(t, ext, row.change)); err == nil {
			t.Errorf("a record with %s validates", row.name)
		}
	}
}
