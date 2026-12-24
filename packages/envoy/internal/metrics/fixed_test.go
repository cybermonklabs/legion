package metrics

import (
	"strings"
	"sync/atomic"
	"testing"
)

func TestAFixedLabelCounterWritesEveryValueAtZeroBeforeAnyCount(t *testing.T) {
	t.Parallel()
	r := New()
	r.NewFixedCounter("envoy_test_sends_total", "Sends the test makes",
		Label{Name: "path", Values: []string{"role", "direct"}},
		Label{Name: "result", Values: []string{"refused", "accepted"}})
	r.NewFixedCounter("envoy_test_receipts_total", "Receipts the test takes")
	const want = "# HELP envoy_test_sends_total Sends the test makes\n" +
		"# TYPE envoy_test_sends_total counter\n" +
		`envoy_test_sends_total{path="direct",result="accepted"} 0` + "\n" +
		`envoy_test_sends_total{path="direct",result="other"} 0` + "\n" +
		`envoy_test_sends_total{path="direct",result="refused"} 0` + "\n" +
		`envoy_test_sends_total{path="other",result="accepted"} 0` + "\n" +
		`envoy_test_sends_total{path="other",result="other"} 0` + "\n" +
		`envoy_test_sends_total{path="other",result="refused"} 0` + "\n" +
		`envoy_test_sends_total{path="role",result="accepted"} 0` + "\n" +
		`envoy_test_sends_total{path="role",result="other"} 0` + "\n" +
		`envoy_test_sends_total{path="role",result="refused"} 0` + "\n" +
		"# HELP envoy_test_receipts_total Receipts the test takes\n" +
		"# TYPE envoy_test_receipts_total counter\n" +
		"envoy_test_receipts_total 0\n"
	if body := scrape(t, r); body != want {
		t.Fatalf("the scrape before any count reads\n%s\nwant\n%s", body, want)
	}
}

func TestAFixedLabelCounterCountsAValueOutsideItsListAsOther(t *testing.T) {
	t.Parallel()
	r := New()
	outcomes := r.NewFixedCounter("envoy_test_outcomes_total", "Outcomes the test counts",
		Label{Name: "outcome", Values: []string{"sent", Other, "done"}})
	sends := r.NewFixedCounter("envoy_test_sends_total", "Sends the test makes",
		Label{Name: "path", Values: []string{"direct"}},
		Label{Name: "result", Values: []string{"accepted"}})

	outcomes.Inc("sent")
	outcomes.Add(2, "sent")
	outcomes.Inc("lost")
	outcomes.Inc(Other)
	outcomes.Inc()
	outcomes.Add(0, "done")
	outcomes.Add(-1, "done")
	sends.Inc("direct", "accepted")
	sends.Inc("direct", "throttled")
	sends.Inc("nowhere", "accepted")
	var unset *FixedCounter
	unset.Inc("sent")

	const want = "# HELP envoy_test_outcomes_total Outcomes the test counts\n" +
		"# TYPE envoy_test_outcomes_total counter\n" +
		`envoy_test_outcomes_total{outcome="done"} 0` + "\n" +
		`envoy_test_outcomes_total{outcome="other"} 3` + "\n" +
		`envoy_test_outcomes_total{outcome="sent"} 3` + "\n" +
		"# HELP envoy_test_sends_total Sends the test makes\n" +
		"# TYPE envoy_test_sends_total counter\n" +
		`envoy_test_sends_total{path="direct",result="accepted"} 1` + "\n" +
		`envoy_test_sends_total{path="direct",result="other"} 1` + "\n" +
		`envoy_test_sends_total{path="other",result="accepted"} 1` + "\n" +
		`envoy_test_sends_total{path="other",result="other"} 0` + "\n"
	if body := scrape(t, r); body != want {
		t.Fatalf("the scrape reads\n%s\nwant\n%s", body, want)
	}
}

func TestAFixedLabelGaugeServesEachValueOfItsList(t *testing.T) {
	t.Parallel()
	r := New()
	paths := Label{Name: "path", Values: []string{"direct", "role"}}
	last := r.NewFixedGauge("envoy_test_last_send_timestamp_seconds", "When the test last sent", paths)
	overdue := r.NewFixedGauge("envoy_test_overdue_messages", "Messages the test holds overdue", paths)
	var age atomic.Int64
	asked := map[string]int{}
	r.NewFixedGaugeFunc("envoy_test_owed_oldest_seconds", "Age of the oldest message the test owes", func(values ...string) float64 {
		asked[strings.Join(values, ",")]++
		if values[0] == "live" {
			return float64(age.Load()) + 0.5
		}
		return 0
	}, Label{Name: "recipient_state", Values: []string{"live", "unresponsive"}})

	const header = "# HELP envoy_test_last_send_timestamp_seconds When the test last sent\n" +
		"# TYPE envoy_test_last_send_timestamp_seconds gauge\n"
	const overdueHeader = "# HELP envoy_test_overdue_messages Messages the test holds overdue\n" +
		"# TYPE envoy_test_overdue_messages gauge\n"
	const funcHeader = "# HELP envoy_test_owed_oldest_seconds Age of the oldest message the test owes\n" +
		"# TYPE envoy_test_owed_oldest_seconds gauge\n"
	before := header +
		`envoy_test_last_send_timestamp_seconds{path="direct"} 0` + "\n" +
		`envoy_test_last_send_timestamp_seconds{path="other"} 0` + "\n" +
		`envoy_test_last_send_timestamp_seconds{path="role"} 0` + "\n" +
		overdueHeader +
		`envoy_test_overdue_messages{path="direct"} 0` + "\n" +
		`envoy_test_overdue_messages{path="other"} 0` + "\n" +
		`envoy_test_overdue_messages{path="role"} 0` + "\n" +
		funcHeader +
		`envoy_test_owed_oldest_seconds{recipient_state="live"} 0.5` + "\n" +
		`envoy_test_owed_oldest_seconds{recipient_state="other"} 0` + "\n" +
		`envoy_test_owed_oldest_seconds{recipient_state="unresponsive"} 0` + "\n"
	if body := scrape(t, r); body != before {
		t.Fatalf("the scrape before any set reads\n%s\nwant\n%s", body, before)
	}

	last.Set(1765300000.25, "direct")
	last.Set(7, "elsewhere")
	overdue.Inc("role")
	overdue.Inc("role")
	overdue.Dec("role")
	overdue.Dec("direct")
	age.Store(12)
	var unset *FixedGauge
	unset.Set(1, "direct")
	unset.Inc("direct")
	unset.Dec("direct")

	after := header +
		`envoy_test_last_send_timestamp_seconds{path="direct"} 1.76530000025e+09` + "\n" +
		`envoy_test_last_send_timestamp_seconds{path="other"} 7` + "\n" +
		`envoy_test_last_send_timestamp_seconds{path="role"} 0` + "\n" +
		overdueHeader +
		`envoy_test_overdue_messages{path="direct"} -1` + "\n" +
		`envoy_test_overdue_messages{path="other"} 0` + "\n" +
		`envoy_test_overdue_messages{path="role"} 1` + "\n" +
		funcHeader +
		`envoy_test_owed_oldest_seconds{recipient_state="live"} 12.5` + "\n" +
		`envoy_test_owed_oldest_seconds{recipient_state="other"} 0` + "\n" +
		`envoy_test_owed_oldest_seconds{recipient_state="unresponsive"} 0` + "\n"
	if body := scrape(t, r); body != after {
		t.Fatalf("the scrape after the sets reads\n%s\nwant\n%s", body, after)
	}
	for _, value := range []string{"live", "unresponsive", Other} {
		if asked[value] != 2 {
			t.Errorf("over two scrapes the gauge function was asked for %q %d times; want 2 (asked: %v)", value, asked[value], asked)
		}
	}
	if len(asked) != 3 {
		t.Errorf("the gauge function was asked for %v; want live, unresponsive and other alone", asked)
	}
}
