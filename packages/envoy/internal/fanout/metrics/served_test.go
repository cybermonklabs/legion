package metrics_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const (
	lateSeries = "envoy_fanout_partition_late_seconds"
	lagSeries  = "envoy_fanout_partition_lag_seconds"
)

func served(t testing.TB, registry *metrics.Registry) map[string]float64 {
	t.Helper()
	answer := httptest.NewRecorder()
	registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := make(map[string]float64)
	for line := range strings.Lines(answer.Body.String()) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		name, text, _ := strings.Cut(strings.TrimSpace(line), " ")
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("the scrape holds %q: %v", line, err)
		}
		series[name] = value
	}
	return series
}

func of(series string, partition int) string {
	return fmt.Sprintf("%s{partition=%q}", series, strconv.Itoa(partition))
}

func stoppedFor(partition int, cause string) string {
	return fmt.Sprintf("envoy_fanout_partition_stopped{partition=%q,cause=%q}", strconv.Itoa(partition), cause)
}

func noPass() int64 { return 0 }
