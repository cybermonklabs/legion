//go:build natslive

package markcheck

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/service"
)

func TestLagScraperWatchCapturesConfiguredPartitions(t *testing.T) {
	t.Parallel()
	const partitions = 2
	r := StartRig(t, RigOptions{Partitions: partitions})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-scraper"))
	scraper := &lagScraper{}
	requireWatch := func(what string) []Sample {
		t.Helper()
		previous := scraper.Samples()
		before := time.Now()
		scraper.Watch(t, f)
		after := time.Now()
		scraper.mu.Lock()
		failed := scraper.failed
		scraper.mu.Unlock()
		if failed != nil {
			t.Fatalf("%s: scrape failed: %v", what, failed)
		}
		samples := scraper.Samples()
		if len(samples) < len(previous) || !slices.Equal(samples[:len(previous)], previous) {
			t.Fatalf("%s: Watch changed earlier samples", what)
		}
		configured := 0
		for _, sample := range samples[len(previous):] {
			if sample.At.Before(before) || sample.At.After(after) {
				t.Errorf("%s: %s was sampled at %s, outside Watch from %s to %s", what, sample.Series, sample.At, before, after)
			}
			if sample.Series != service.PartitionsConfiguredSeries {
				continue
			}
			configured++
			if sample.Value != partitions {
				t.Errorf("%s: %s reads %g, want the configured %d partitions", what, sample.Series, sample.Value, partitions)
			}
		}
		if configured != 1 {
			t.Fatalf("%s: Watch captured %d %s samples before return, want exactly one", what, configured, service.PartitionsConfiguredSeries)
		}
		return samples
	}

	samples := requireWatch("initial selection")
	const threshold = 5 * time.Minute
	at := samples[0].At.Add(threshold + 2*LagScrapeEvery)
	fired, err := FiringAt(lagRuleAt(t, threshold), samples, []time.Time{at})
	if err != nil {
		t.Fatalf("judge %s over Watch's actual samples: %v", LagRule, err)
	}
	if len(fired) != 1 || !fired[0] {
		t.Errorf("%s at %s fired %v, want [true] after the only scrape aged past %s", LagRule, at, fired, threshold)
	}

	scraper.Watch(t, nil)
	if got := scraper.Samples(); !slices.Equal(got, samples) {
		t.Fatalf("Watch(nil) changed samples from %d to %d", len(samples), len(got))
	}
	scraper.scrape()
	if got := scraper.Samples(); !slices.Equal(got, samples) {
		t.Fatalf("a scrape after Watch(nil) changed samples from %d to %d", len(samples), len(got))
	}
	requireWatch("reselection after Watch(nil)")
}
