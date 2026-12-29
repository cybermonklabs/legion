package markcheck

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	standingSeries = "envoy_marks_standing"
	oldestSeries   = "envoy_marks_oldest_seconds"
	waitsSeries    = "envoy_marks_mail_waits_seconds"
	hourRule       = "envoy_marks_copy_unhandled_hour"
	// hour stands for the hour of the rule, since the tests give promtool one sample a second as one a minute.
	hour = 8 * time.Second
)

type report struct {
	*process
	t       *testing.T
	mu      sync.Mutex
	from    *fanout
	samples []map[string]float64
}

func (w *world) startReport(f *fanout) *report {
	w.t.Helper()
	r := &report{t: w.t, from: f}
	r.process = w.start(time.Second, r.samplesOnce)
	return r
}

func (r *report) samplesOnce(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sample := map[string]float64{}
	lines := bufio.NewScanner(bytes.NewReader(r.from.served.Text(standingSeries, oldestSeries, waitsSeries)))
	for lines.Scan() {
		name, text, _ := strings.Cut(lines.Text(), " ")
		if value, err := strconv.ParseFloat(text, 64); err == nil && !strings.HasPrefix(name, "#") {
			sample[name] = value
		}
	}
	r.samples = append(r.samples, sample)
	return nil
}

func (r *report) next() (int, map[string]float64) {
	r.t.Helper()
	r.mu.Lock()
	number := len(r.samples)
	r.mu.Unlock()
	testwait.Eventually(r.t, "the next sample of the report", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.samples) > number
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	return number, r.samples[number]
}

func (r *report) reaches(series string, value float64) (number int) {
	r.t.Helper()
	return r.serves(20, fmt.Sprintf("%s reaches %g", series, value), func(sample map[string]float64) bool { return sample[series] >= value })
}

func (r *report) falls(series string) (number int) {
	r.t.Helper()
	return r.serves(20, series+" is 0", func(sample map[string]float64) bool {
		value, isServed := sample[series]
		return isServed && value == 0
	})
}

// serves returns the number of the first of the next samples, one a second, that isIt holds for.
func (r *report) serves(samples int, words string, isIt func(map[string]float64) bool) int {
	r.t.Helper()
	for range samples {
		if number, sample := r.next(); isIt(sample) {
			return number
		}
	}
	require.Fail(r.t, fmt.Sprintf("none of %d samples says that %s", samples, words))
	return 0
}

func (r *report) judged(limit time.Duration, fires map[int]bool) {
	r.t.Helper()
	rules, err := alertrules.Load(filepath.Join("..", "..", "alerts", "delivery.rules.yaml"))
	require.NoError(r.t, err)
	group, err := rules.Render(alertrules.Values{hourRule: {"seconds": limit.Seconds()}})
	require.NoError(r.t, err)
	at := slices.IndexFunc(group.Rules, func(rule alertrules.AlertingRule) bool { return rule.Alert == hourRule })
	group.Rules = group.Rules[at : at+1]
	rendered, err := group.Marshal()
	require.NoError(r.t, err)

	r.mu.Lock()
	values := make([]string, len(r.samples))
	for i, sample := range r.samples {
		values[i] = "_"
		if value, isServed := sample[waitsSeries]; isServed {
			values[i] = strconv.FormatFloat(value, 'f', 3, 64)
		}
	}
	r.mu.Unlock()
	r.t.Logf("the longest wait that fan-out served each second: %s", strings.Join(values, " "))
	type alert struct {
		Annotations map[string]string `json:"exp_annotations"`
	}
	type expected struct {
		At     string  `json:"eval_time"`
		Name   string  `json:"alertname"`
		Alerts []alert `json:"exp_alerts"`
	}
	var expects []expected
	for number, isFiring := range fires {
		one := expected{At: fmt.Sprintf("%dm", number), Name: hourRule, Alerts: []alert{}}
		if isFiring {
			one.Alerts = append(one.Alerts, alert{group.Rules[0].Annotations})
		}
		expects = append(expects, one)
	}
	test, err := json.Marshal(map[string]any{
		"rule_files": []string{"rules.yaml"}, "evaluation_interval": "1m",
		"tests": []any{map[string]any{"interval": "1m", "alert_rule_test": expects,
			"input_series": []any{map[string]string{"series": waitsSeries + `{pod="fanout"}`, "values": strings.Join(values, " ")}}}},
	})
	require.NoError(r.t, err)
	dir := r.t.TempDir()
	require.NoError(r.t, os.WriteFile(filepath.Join(dir, "rules.yaml"), rendered, 0o600))
	require.NoError(r.t, os.WriteFile(filepath.Join(dir, "test.yaml"), test, 0o600))
	said, err := exec.CommandContext(testwait.Context(r.t), promtool(), "test", "rules", filepath.Join(dir, "test.yaml")).CombinedOutput()
	require.NoError(r.t, err, "the hour rule at %s over %v:\n%s", limit, values, said)
}

func promtool() string {
	if path := os.Getenv("PROMTOOL_RUNFILE"); path != "" {
		return filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(path))
	}
	return "promtool"
}
