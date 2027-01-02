package metrics

import (
	"strconv"
	"strings"
	"testing"
)

// A float gauge writes 0 until it is set, and then the value it was set to, exactly: a timestamp
// in seconds with its fraction reads back as the float it was set to, as does a part of a second.
// A nil float gauge takes a set and stores nothing, as a nil Gauge does.
func TestAFloatGaugeWritesItsValue(t *testing.T) {
	t.Parallel()
	r := New()
	sent := r.NewFloatGauge("envoy_test_last_send_timestamp_seconds", "When the test last sent")
	const header = "# HELP envoy_test_last_send_timestamp_seconds When the test last sent\n" +
		"# TYPE envoy_test_last_send_timestamp_seconds gauge\n"
	if body, want := scrape(t, r), header+"envoy_test_last_send_timestamp_seconds 0\n"; body != want {
		t.Fatalf("the scrape before any set reads %q; want %q", body, want)
	}

	var unset *FloatGauge
	unset.Set(3)
	unset.Raise(3)
	for _, row := range []struct {
		value float64
		text  string
	}{
		{1765300000.25, "1.76530000025e+09"},
		{0.125, "0.125"},
		{42, "42"},
	} {
		sent.Set(row.value)
		body := scrape(t, r)
		if want := header + "envoy_test_last_send_timestamp_seconds " + row.text + "\n"; body != want {
			t.Fatalf("the scrape after a set of %v reads %q; want %q", row.value, body, want)
		}
		written := strings.TrimSuffix(strings.TrimPrefix(body, header+"envoy_test_last_send_timestamp_seconds "), "\n")
		if read, err := strconv.ParseFloat(written, 64); err != nil || read != row.value {
			t.Fatalf("the written value %q reads back as %v (%v); want %v", written, read, err, row.value)
		}
	}
}

func TestARaiseNeverLowersAFloatGauge(t *testing.T) {
	t.Parallel()
	r := New()
	oldest := r.NewFloatGauge("envoy_test_oldest_seconds", "How old the oldest one is")
	for _, row := range []struct{ raise, want float64 }{{2.5, 2.5}, {1, 2.5}, {3, 3}} {
		oldest.Raise(row.raise)
		if body, want := scrape(t, r), "envoy_test_oldest_seconds "+strconv.FormatFloat(row.want, 'g', -1, 64)+"\n"; !strings.HasSuffix(body, want) {
			t.Errorf("the scrape after a raise to %v reads %q; want %q", row.raise, body, want)
		}
	}
}
