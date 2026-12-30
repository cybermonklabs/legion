package metrics

import (
	"math"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func scrape(t *testing.T, r *Registry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	return recorder.Body.String()
}

func TestAnOptionalGaugeWritesNoSampleWhenItsFunctionReportsNone(t *testing.T) {
	var value atomic.Int64
	var known atomic.Bool
	r := New()
	r.NewOptionalGaugeFunc("envoy_test_listed", "Rows the test lists", func() (int64, bool) {
		return value.Load(), known.Load()
	})

	body := scrape(t, r)
	for _, line := range []string{"# HELP envoy_test_listed Rows the test lists\n", "# TYPE envoy_test_listed gauge\n"} {
		if !strings.Contains(body, line) {
			t.Fatalf("scrape with no value lacks %q:\n%s", line, body)
		}
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "envoy_test_listed") {
			t.Fatalf("scrape with no value has the sample %q:\n%s", line, body)
		}
	}

	known.Store(true)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_listed 0\n") {
		t.Fatalf("scrape of a known zero lacks the sample 0:\n%s", body)
	}
	value.Store(3)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_listed 3\n") {
		t.Fatalf("scrape of a known 3 lacks the sample 3:\n%s", body)
	}
}

func TestANilGaugeTakesASetAndStoresNothing(t *testing.T) {
	var unset *Gauge
	unset.Set(7)
	r := New()
	r.NewGauge("envoy_test_held", "Seconds the test holds").Set(7)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_held 7\n") {
		t.Fatalf("scrape of a gauge set to 7 lacks the sample 7:\n%s", body)
	}
}

func TestADeclaredCounterReadsZeroBeforeItsFirstIncrement(t *testing.T) {
	var unset *Counter
	unset.Declare()
	r := New()
	declared := r.NewCounter("envoy_test_declared_total", "Writes the test counts")
	declared.Declare()
	labelled := r.NewCounter("envoy_test_labelled_total", "Writes the test counts by kind")
	labelled.Declare([2]string{"kind", "repair"})
	r.NewCounter("envoy_test_undeclared_total", "Writes the test never declares").Add(0)
	const help = "# HELP envoy_test_declared_total Writes the test counts\n" +
		"# TYPE envoy_test_declared_total counter\n"
	const labelledHelp = "# HELP envoy_test_labelled_total Writes the test counts by kind\n" +
		"# TYPE envoy_test_labelled_total counter\n"
	const undeclared = "# HELP envoy_test_undeclared_total Writes the test never declares\n" +
		"# TYPE envoy_test_undeclared_total counter\n"
	if body, want := scrape(t, r), help+"envoy_test_declared_total 0\n"+
		labelledHelp+`envoy_test_labelled_total{kind="repair"} 0`+"\n"+undeclared; body != want {
		t.Fatalf("before any increment the scrape reads\n%s\nwant\n%s", body, want)
	}
	declared.Inc()
	declared.Declare()
	labelled.Inc([2]string{"kind", "repair"})
	if body, want := scrape(t, r), help+"envoy_test_declared_total 1\n"+
		labelledHelp+`envoy_test_labelled_total{kind="repair"} 1`+"\n"+undeclared; body != want {
		t.Fatalf("after one increment of each declared series the scrape reads\n%s\nwant\n%s", body, want)
	}
}

func TestADurationCounterAccumulatesNanosecondsAndExportsSeconds(t *testing.T) {
	t.Parallel()
	r := New()
	duration := r.NewDurationCounter("envoy_test_read_seconds_total", "Seconds spent reading")
	labels := [][2]string{{"session", "0"}, {"scope", "graphs"}}
	duration.Declare(labels...)
	const sample = `envoy_test_read_seconds_total{session="0",scope="graphs"} `
	for _, step := range []struct {
		add  time.Duration
		want string
	}{
		{0, "0"},
		{125 * time.Millisecond, "0.125"},
		{375 * time.Millisecond, "0.5"},
		{-time.Second, "0.5"},
		{time.Second, "1.5"},
		{time.Nanosecond, "1.500000001"},
	} {
		duration.Add(int64(step.add), labels...)
		body := scrape(t, r)
		if !strings.Contains(body, "# TYPE envoy_test_read_seconds_total counter\n") ||
			!strings.Contains(body, "\n"+sample+step.want+"\n") {
			t.Fatalf("after adding %s the duration counter lacks %s%s:\n%s", step.add, sample, step.want, body)
		}
		duration.Declare(labels...)
	}
	duration.Add(int64(250*time.Millisecond), [2]string{"session", "1"}, [2]string{"scope", "rerank"})
	if body := scrape(t, r); !strings.Contains(body, "\n"+sample+"1.500000001\n") ||
		!strings.Contains(body, "\n"+`envoy_test_read_seconds_total{session="1",scope="rerank"} 0.25`+"\n") {
		t.Fatalf("adding another session changed the first session or lost the second:\n%s", body)
	}
}

func TestAnIntegerCounterKeepsPrecisionBesideADurationCounter(t *testing.T) {
	t.Parallel()
	r := New()
	count := r.NewCounter("envoy_test_bytes_total", "Bytes read")
	r.NewDurationCounter("envoy_test_read_seconds_total", "Seconds spent reading").Add(int64(125 * time.Millisecond))
	count.Add(9_007_199_254_740_992)
	count.Inc()
	count.Add(0)
	count.Add(-1)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_bytes_total 9007199254740993\n") {
		t.Fatalf("an integer counter lost precision or moved backwards:\n%s", body)
	}
}

func TestACounterSuppliesItsDeclaredAndCountedSeriesToAGauge(t *testing.T) {
	t.Parallel()
	registry := New()
	counter := registry.NewCounter("envoy_test_counts_total", "Events the test counts")
	registry.NewGaugeSetFunc("envoy_test_counts", "Events the test counts", counter.Samples)
	requireSamples := func(want ...string) {
		t.Helper()
		var got []string
		for line := range strings.Lines(scrape(t, registry)) {
			if strings.HasPrefix(line, "envoy_test_counts{") {
				got = append(got, strings.TrimSpace(line))
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the counter-backed gauge serves %q; want %q", got, want)
		}
	}
	requireSamples()
	labels := [][2]string{{"stream", "notifications"}, {"writer", "session"}}
	counter.Declare(labels...)
	labels[1][1] = "caller-reused-the-label-slice"
	requireSamples(`envoy_test_counts{stream="notifications",writer="session"} 0`)
	counter.Inc([2]string{"stream", "notifications"}, [2]string{"writer", "session"})
	counter.Add(2, [2]string{"stream", "notifications"}, [2]string{"writer", "role"})
	requireSamples(
		`envoy_test_counts{stream="notifications",writer="role"} 2`,
		`envoy_test_counts{stream="notifications",writer="session"} 1`)
	counter.Declare([2]string{"stream", "notifications"}, [2]string{"writer", "session"})
	counter.Inc([2]string{"stream", "notifications"}, [2]string{"writer", "role"})
	requireSamples(
		`envoy_test_counts{stream="notifications",writer="role"} 3`,
		`envoy_test_counts{stream="notifications",writer="session"} 1`)
	var unset *Counter
	if samples := unset.Samples(); len(samples) != 0 {
		t.Fatalf("an unset counter supplies %+v; want no gauge samples", samples)
	}
}

func TestAFloatGaugeWritesNaNAsNaN(t *testing.T) {
	var value atomic.Uint64
	r := New()
	r.NewFloatGaugeFunc("envoy_test_age_seconds", "Seconds the test's observation is old", func() float64 {
		return math.Float64frombits(value.Load())
	})
	r.NewGaugeFunc("envoy_test_revision", "The revision the test holds", func() int64 { return 7 })
	for _, row := range []struct {
		value  float64
		sample string
	}{
		{math.NaN(), "NaN"},
		{0, "0"},
		{599.5, "599.5"},
		{600, "600"},
		{math.Inf(1), "+Inf"},
		{math.Inf(-1), "-Inf"},
	} {
		value.Store(math.Float64bits(row.value))
		body := scrape(t, r)
		for _, line := range []string{"# TYPE envoy_test_age_seconds gauge\n", "\nenvoy_test_age_seconds " + row.sample + "\n", "\nenvoy_test_revision 7\n"} {
			if !strings.Contains(body, line) {
				t.Fatalf("scrape of %v lacks %q:\n%s", row.value, line, body)
			}
		}
	}
}

func TestAGaugeSetWritesTheSeriesItsFunctionAnswersAtEachScrape(t *testing.T) {
	var mu sync.Mutex
	var current []GaugeSample
	r := New()
	r.NewGaugeSetFunc("envoy_test_refused", "Secrets the test refuses", func() []GaugeSample {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(current)
	})
	const header = "# HELP envoy_test_refused Secrets the test refuses\n# TYPE envoy_test_refused gauge\n"
	a := GaugeSample{Labels: [][2]string{{"secret", "a"}, {"reason", "no-current-value"}}, Value: 1}
	b := GaugeSample{Labels: [][2]string{{"secret", "b"}, {"reason", "owner-tag-missing"}}, Value: 1}
	for _, step := range []struct {
		name    string
		samples []GaugeSample
		want    string
	}{
		{"an empty set", nil, header},
		{"two series, answered out of order", []GaugeSample{b, a}, header +
			`envoy_test_refused{secret="a",reason="no-current-value"} 1` + "\n" +
			`envoy_test_refused{secret="b",reason="owner-tag-missing"} 1` + "\n"},
		{"one of them gone", []GaugeSample{b}, header +
			`envoy_test_refused{secret="b",reason="owner-tag-missing"} 1` + "\n"},
		{"the set empty again", nil, header},
	} {
		mu.Lock()
		current = step.samples
		mu.Unlock()
		if body := scrape(t, r); body != step.want {
			t.Fatalf("%s: the scrape reads %q; want %q", step.name, body, step.want)
		}
	}
}

func TestAGaugeGroupWritesEveryFamilyFromOneCallAtEachScrape(t *testing.T) {
	var calls atomic.Int64
	r := New()
	r.NewGaugeGroupFunc([]GaugeFamily{
		{Name: "envoy_test_count", Help: "Rows the test counts"},
		{Name: "envoy_test_stamp", Help: "Call the test stamps"},
		{Name: "envoy_test_empty", Help: "Rows the test never answers"},
	}, func() [][]GaugeSample {
		call := calls.Add(1)
		return [][]GaugeSample{{{Value: call}}, {{Labels: [][2]string{{"call", "this"}}, Value: call}}, nil}
	})
	want := "# HELP envoy_test_count Rows the test counts\n# TYPE envoy_test_count gauge\nenvoy_test_count 1\n" +
		"# HELP envoy_test_stamp Call the test stamps\n# TYPE envoy_test_stamp gauge\nenvoy_test_stamp{call=\"this\"} 1\n" +
		"# HELP envoy_test_empty Rows the test never answers\n# TYPE envoy_test_empty gauge\n"
	if body := scrape(t, r); body != want || calls.Load() != 1 {
		t.Fatalf("one scrape made %d calls and reads %q; want one call and %q", calls.Load(), body, want)
	}
	if text := string(r.Text("envoy_test_stamp")); text != "# HELP envoy_test_stamp Call the test stamps\n# TYPE envoy_test_stamp gauge\nenvoy_test_stamp{call=\"this\"} 2\n" || calls.Load() != 2 {
		t.Fatalf("a read of one family made %d calls in all and reads %q", calls.Load(), text)
	}
}

// A read by prefix writes each metric whose name starts with the prefix, of every kind, exactly as
// a scrape writes it, and leaves out every other metric without calling its function.
func TestAReadByPrefixWritesEveryMetricOfThePrefixAndCallsNoOther(t *testing.T) {
	t.Parallel()
	r := New()
	r.NewCounter("envoy_test_total", "Calls the test counts").Inc([2]string{"kind", "a"})
	r.NewHistogram("envoy_test_seconds", "Waits the test times", []float64{1}).Observe(0.5)
	r.NewGaugeFunc("envoy_test_held", "Rows the test holds", func() int64 { return 3 })
	r.NewCounter("other_test_total", "Calls of another family").Inc()
	var otherCalls atomic.Int64
	r.NewGaugeFunc("other_test_held", "Rows of another family", func() int64 { otherCalls.Add(1); return 1 })
	want := "# HELP envoy_test_total Calls the test counts\n# TYPE envoy_test_total counter\nenvoy_test_total{kind=\"a\"} 1\n" +
		"# HELP envoy_test_seconds Waits the test times\n# TYPE envoy_test_seconds histogram\n" +
		"envoy_test_seconds_bucket{le=\"1\"} 1\nenvoy_test_seconds_bucket{le=\"+Inf\"} 1\nenvoy_test_seconds_sum 0.5\nenvoy_test_seconds_count 1\n" +
		"# HELP envoy_test_held Rows the test holds\n# TYPE envoy_test_held gauge\nenvoy_test_held 3\n"
	if text := string(r.TextWithPrefix("envoy_test_")); text != want || otherCalls.Load() != 0 {
		t.Fatalf("the read of envoy_test_ called the other family's function %d times and reads %q; want no call and %q", otherCalls.Load(), text, want)
	}
	if text := string(r.TextWithPrefix("absent_")); text != "" {
		t.Errorf("the read of a prefix no metric has reads %q, want nothing", text)
	}
}

func TestALabelValueIsEscapedAsTheTextFormatRequires(t *testing.T) {
	for _, row := range []struct{ name, value, want string }{
		{"a backslash", `projects/1/secrets/a\b`, `projects/1/secrets/a\\b`},
		{"a double quote", `ada "the owner"`, `ada \"the owner\"`},
		{"a line feed", "first\nsecond", `first\nsecond`},
		{"all three together", "\\\"\n", `\\\"\n`},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := New()
			r.NewCounter("envoy_test_total", "A counter").Inc([2]string{"secret", row.value})
			r.NewGaugeSetFunc("envoy_test_refused", "A gauge set", func() []GaugeSample {
				return []GaugeSample{{Labels: [][2]string{{"secret", row.value}}, Value: 1}}
			})
			body := scrape(t, r)
			for _, want := range []string{
				`envoy_test_total{secret="` + row.want + `"} 1`,
				`envoy_test_refused{secret="` + row.want + `"} 1`,
			} {
				if !strings.Contains(body, "\n"+want+"\n") {
					t.Errorf("the scrape has no line %q:\n%s", want, body)
				}
			}
		})
	}
}

func TestAPlainLabelValueIsWrittenAsItIs(t *testing.T) {
	r := New()
	received := r.NewCounter("envoy_messages_received_total", "Total messages received")
	received.Inc([2]string{"source", "agent"})
	received.Add(2, [2]string{"source", "github"}, [2]string{"topic_prefix", "notifications.github"})
	r.NewHistogram("envoy_delivery_duration_seconds", "Duration of delivery", []float64{0.5, 1}).
		Observe(0.25, [2]string{"delivery_status", "delivered"})
	r.NewGauge("envoy_active_sessions", "Number of active sessions").Set(4)
	r.NewGaugeFunc("envoy_consumer_pending", "Number of pending messages", func() int64 { return 5 })
	const want = "# HELP envoy_messages_received_total Total messages received\n" +
		"# TYPE envoy_messages_received_total counter\n" +
		`envoy_messages_received_total{source="agent"} 1` + "\n" +
		`envoy_messages_received_total{source="github",topic_prefix="notifications.github"} 2` + "\n" +
		"# HELP envoy_delivery_duration_seconds Duration of delivery\n" +
		"# TYPE envoy_delivery_duration_seconds histogram\n" +
		`envoy_delivery_duration_seconds_bucket{delivery_status="delivered",le="0.5"} 1` + "\n" +
		`envoy_delivery_duration_seconds_bucket{delivery_status="delivered",le="1"} 1` + "\n" +
		`envoy_delivery_duration_seconds_bucket{delivery_status="delivered",le="+Inf"} 1` + "\n" +
		`envoy_delivery_duration_seconds_sum{delivery_status="delivered"} 0.25` + "\n" +
		`envoy_delivery_duration_seconds_count{delivery_status="delivered"} 1` + "\n" +
		"# HELP envoy_active_sessions Number of active sessions\n" +
		"# TYPE envoy_active_sessions gauge\n" +
		"envoy_active_sessions 4\n" +
		"# HELP envoy_consumer_pending Number of pending messages\n" +
		"# TYPE envoy_consumer_pending gauge\n" +
		"envoy_consumer_pending 5\n"
	if body := scrape(t, r); body != want {
		t.Fatalf("the scrape reads\n%s\nwant\n%s", body, want)
	}
}

//nolint:paralleltest // it counts allocations with testing.AllocsPerRun, which counts every allocation of the process and panics during a parallel test.
func TestASecondsCounterRendersItsSeriesInSecondsAsACounter(t *testing.T) {
	r := New()
	charged := r.NewSecondsCounter("envoy_test_charged_seconds_total", "Seconds the test charges")
	person := charged.Series([2]string{"caller_kind", "person"})
	address := charged.Series([2]string{"caller_kind", "address"})
	const header = "# HELP envoy_test_charged_seconds_total Seconds the test charges\n" +
		"# TYPE envoy_test_charged_seconds_total counter\n"
	if body, want := scrape(t, r), header+
		`envoy_test_charged_seconds_total{caller_kind="address"} 0.000`+"\n"+
		`envoy_test_charged_seconds_total{caller_kind="person"} 0.000`+"\n"; body != want {
		t.Fatalf("the first scrape reads %q; want %q", body, want)
	}

	person.Add(1500 * time.Millisecond)
	person.Add(-40 * time.Millisecond)
	address.Add(7 * time.Millisecond)
	if again := charged.Series([2]string{"caller_kind", "person"}); again != person {
		t.Fatal("binding the person series again gave another series")
	}
	var unset *SecondsSeries
	unset.Add(5 * time.Millisecond)
	if body, want := scrape(t, r), header+
		`envoy_test_charged_seconds_total{caller_kind="address"} 0.007`+"\n"+
		`envoy_test_charged_seconds_total{caller_kind="person"} 1.500`+"\n"; body != want {
		t.Fatalf("after 1500 ms to person, -40 ms to person and 7 ms to address, the scrape reads %q; want %q", body, want)
	}
	if text := string(r.Text("envoy_test_charged_seconds_total")); !strings.Contains(text, `{caller_kind="person"} 1.500`+"\n") {
		t.Errorf("Text of the counter reads %q, want its person series at 1.500", text)
	}

	if allocations := testing.AllocsPerRun(100, func() { person.Add(3 * time.Millisecond) }); allocations != 0 {
		t.Errorf("an add to a bound series allocated %v times, want 0", allocations)
	}
}

// A series sums the time each add carries below a millisecond, and a scrape cuts the sum to the
// millisecond, so it never reads more than the time added.
func TestASecondsSeriesSumsTheTimeBelowAMillisecond(t *testing.T) {
	t.Parallel()
	r := New()
	person := r.NewSecondsCounter("envoy_test_charged_seconds_total", "Seconds the test charges").Series([2]string{"caller_kind", "person"})
	const header = "# HELP envoy_test_charged_seconds_total Seconds the test charges\n" +
		"# TYPE envoy_test_charged_seconds_total counter\n"
	person.Add(0)
	person.Add(-time.Second)
	if body, want := scrape(t, r), header+`envoy_test_charged_seconds_total{caller_kind="person"} 0.000`+"\n"; body != want {
		t.Fatalf("after adds of 0 and of -1 s, the scrape reads %q; want %q", body, want)
	}
	for range 3 {
		person.Add(400 * time.Microsecond)
	}
	if body, want := scrape(t, r), header+`envoy_test_charged_seconds_total{caller_kind="person"} 0.001`+"\n"; body != want {
		t.Fatalf("after three adds of 400 µs, the scrape reads %q; want %q, their 1.2 ms cut to the millisecond", body, want)
	}
}

// The registry's read lists each metric it serves, in the order its scrape writes them: its name,
// its type, and its labels in the order its samples write them. A fixed-label metric gives each
// label's list, Other among its values once, before any count; so does a histogram's maximum
// gauge, the histogram's lists. A metric that can carry no label is fixed with none. A metric
// whose labels are whatever its callers pass is not fixed, and its label names are those its
// samples carry at the read, none for one with no sample yet. The read is a copy: what a reader
// does to it changes nothing the next read lists.
func TestTheRegistryListsEachSeriesWithItsLabelValues(t *testing.T) {
	t.Parallel()
	r := New()
	received := r.NewCounter("envoy_test_received_total", "Messages the test receives")
	received.Inc([2]string{"source", "agent"})
	received.Inc([2]string{"source", "github"}, [2]string{"topic_prefix", "notifications.github"})
	r.NewCounter("envoy_test_unwritten_total", "A counter the test never counts")
	r.NewHistogram("envoy_test_duration_seconds", "Seconds the test observes", []float64{1}).
		Observe(0.5, [2]string{"delivery_status", "delivered"})
	r.NewGauge("envoy_test_active", "Sessions the test holds")
	r.NewGaugeFunc("envoy_test_pending", "Messages the test leaves pending", func() int64 { return 1 })
	r.NewFloatGaugeFunc("envoy_test_ratio", "A fraction the test computes", func() float64 { return 0.5 })
	r.NewGaugeSetFunc("envoy_test_refused", "Secrets the test refuses", func() []GaugeSample {
		return []GaugeSample{{Labels: [][2]string{{"secret", "a"}, {"reason", "no-current-value"}}, Value: 1}}
	})
	r.NewFixedCounter("envoy_test_outcomes_total", "Outcomes the test counts",
		Label{Name: "outcome", Values: []string{"sent", "done"}})
	r.NewFixedGauge("envoy_test_last_send_timestamp_seconds", "When the test last sent",
		Label{Name: "path", Values: []string{"direct", Other, "role"}})
	r.NewFixedGaugeFunc("envoy_test_owed_oldest_seconds", "Age of the oldest message the test owes",
		func(...string) float64 { return 0 }, Label{Name: "recipient_state", Values: []string{"live", "unresponsive"}})
	r.NewFloatGauge("envoy_test_started_timestamp_seconds", "When the test started")
	r.NewFixedHistogramWithMax("envoy_test_receipt_seconds", "Seconds from a send to its receipt", []float64{1}, nil,
		Label{Name: "path", Values: []string{"direct", "role"}})
	r.NewFixedHistogram("envoy_test_stored_bytes", "Bytes the test stores", []float64{1},
		Label{Name: "family", Values: []string{"session"}}, Label{Name: "kind", Values: []string{"direct"}})

	paths := []Label{{Name: "path", Values: []string{"direct", "role", Other}}}
	want := []Series{
		{Name: "envoy_test_received_total", Type: "counter", Labels: []Label{{Name: "source"}, {Name: "topic_prefix"}}},
		{Name: "envoy_test_unwritten_total", Type: "counter"},
		{Name: "envoy_test_duration_seconds", Type: "histogram", Labels: []Label{{Name: "delivery_status"}}},
		{Name: "envoy_test_active", Type: "gauge", Fixed: true},
		{Name: "envoy_test_pending", Type: "gauge", Fixed: true},
		{Name: "envoy_test_ratio", Type: "gauge", Fixed: true},
		{Name: "envoy_test_refused", Type: "gauge", Labels: []Label{{Name: "secret"}, {Name: "reason"}}},
		{Name: "envoy_test_outcomes_total", Type: "counter", Fixed: true,
			Labels: []Label{{Name: "outcome", Values: []string{"sent", "done", Other}}}},
		{Name: "envoy_test_last_send_timestamp_seconds", Type: "gauge", Fixed: true,
			Labels: []Label{{Name: "path", Values: []string{"direct", Other, "role"}}}},
		{Name: "envoy_test_owed_oldest_seconds", Type: "gauge", Fixed: true,
			Labels: []Label{{Name: "recipient_state", Values: []string{"live", "unresponsive", Other}}}},
		{Name: "envoy_test_started_timestamp_seconds", Type: "gauge", Fixed: true},
		{Name: "envoy_test_receipt_seconds", Type: "histogram", Fixed: true, Labels: paths},
		{Name: "envoy_test_receipt_seconds_max", Type: "gauge", Fixed: true, Labels: paths},
		{Name: "envoy_test_stored_bytes", Type: "histogram", Fixed: true, Labels: []Label{
			{Name: "family", Values: []string{"session", Other}},
			{Name: "kind", Values: []string{"direct", Other}},
		}},
	}
	got := r.Series()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the registry lists\n%+v\nwant\n%+v", got, want)
	}

	got[7].Labels[0].Values[0] = "changed"
	got[11].Labels[0].Name = "changed"
	if again := r.Series(); !reflect.DeepEqual(again, want) {
		t.Fatalf("after a change to the first read, the registry lists\n%+v\nwant\n%+v", again, want)
	}
}

func TestADeclaredSeriesRendersAtZeroBeforeItsFirstRise(t *testing.T) {
	t.Parallel()
	r := New()
	wakes := r.NewCounter("envoy_test_wakes_total", "Wakes the test counts")
	declared := [][2]string{{"kind", "agent_message"}, {"cause", "no_entry"}}
	const sample = `envoy_test_wakes_total{kind="agent_message",cause="no_entry"} `
	wakes.Add(0, declared...)
	wakes.Add(0, [2]string{"kind", "role_message"}, [2]string{"cause", "not_a_legion_role"})
	if body := scrape(t, r); strings.Contains(body, "envoy_test_wakes_total{") {
		t.Fatalf("a series raised by 0 and declared by nothing renders:\n%s", body)
	}
	wakes.Declare(declared...)
	if body := scrape(t, r); !strings.Contains(body, "\n"+sample+"0\n") || strings.Contains(body, "role_message") {
		t.Fatalf("the declared series does not render at 0 alone:\n%s", body)
	}
	wakes.Inc(declared...)
	if body := scrape(t, r); !strings.Contains(body, "\n"+sample+"1\n") {
		t.Fatalf("the declared series does not render 1 after one Inc:\n%s", body)
	}
	wakes.Declare(declared...)
	if body := scrape(t, r); !strings.Contains(body, "\n"+sample+"1\n") {
		t.Fatalf("a Declare after the Inc moved the series off 1:\n%s", body)
	}
	var unset *Counter
	unset.Declare(declared...)
}
