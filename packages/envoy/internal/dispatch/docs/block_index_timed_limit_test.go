package docs

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

func init() {
	stepsStopped = func(t *testing.T, service *Service) func() int {
		registry := metrics.New()
		service.store.Pool.RegisterTurnMetrics(registry)
		return func() int {
			const metric = "envoy_dispatch_background_holds_ended_total"
			stopped, series := 0, 0
			for line := range strings.Lines(string(registry.Text(metric))) {
				if !strings.HasPrefix(line, metric+"{") {
					continue
				}
				count, err := strconv.Atoi(line[strings.LastIndexByte(line, ' ')+1 : len(line)-1])
				if err != nil {
					t.Fatalf("read the count in %q: %v", line, err)
				}
				stopped, series = stopped+count, series+1
			}
			if series == 0 {
				t.Fatalf("the metrics have no %s: this test proves nothing of the limit", metric)
			}
			return stopped
		}
	}
}
