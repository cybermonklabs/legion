package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestUnstampedCountsSurviveUnusableScrapes(t *testing.T) {
	t.Parallel()
	series := func(n int) map[string]float64 {
		d := map[string]float64{}
		histObs(d, liveDeliveryMetric, map[string]string{"path": string(events.DeliveredSocket)}, slices.Repeat([]float64{0.1}, n)...)
		return d
	}
	scrape := func(intervals int, n int) processScrape {
		return processScrape{At: winStart.Add(time.Duration(intervals) * judgeScrapeInterval), Series: series(n)}
	}
	const unstampedLog = "msg=\"dispatch: live delivery unstamped\" total=2\nmsg=\"dispatch: live delivery unstamped\" total=7\n"
	finalLog := func(complete bool) string {
		var b strings.Builder
		b.WriteString(unstampedLog)
		final := series(40)
		for key, value := range final {
			fmt.Fprintf(&b, "msg=%q\n", fmt.Sprintf("dispatch: final metrics %s %g", key, value))
		}
		fmt.Fprintf(&b, "msg=\"dispatch: final metrics end\" lines=%d complete=%t\n", len(final), complete)
		return b.String()
	}
	completeLog, incompleteLog := finalLog(true), finalLog(false)
	drained := []processScrape{scrape(0, 10)}
	for i := 1; winStart.Add(time.Duration(i) * judgeScrapeInterval).Before(winEnd.Add(finalScrapeDrain + judgeScrapeInterval)); i++ {
		drained = append(drained, scrape(i, 40))
	}
	before := drained[:len(drained)-1]

	for _, c := range []struct {
		name       string
		record     judgeProcessRecord
		log        string
		wantCount  float64
		unmeasured bool
		byScrape   bool
	}{
		{name: "record without scrapes", unmeasured: true},
		{name: "log without scrapes", log: unstampedLog, unmeasured: true},
		{name: "complete final without scrapes", record: judgeProcessRecord{Ended: true}, log: completeLog, unmeasured: true},
		{name: "no baseline", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(1, 40)}}, log: completeLog, unmeasured: true},
		{name: "stale baseline", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(-3, 10), scrape(1, 40)}}, log: completeLog, unmeasured: true},
		{name: "incomplete final", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(0, 10), scrape(1, 20)}}, log: incompleteLog, wantCount: 30, unmeasured: true},
		{name: "missing final", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(0, 10), scrape(1, 20)}}, wantCount: 10, unmeasured: true},
		{name: "missing final, scraped after the drain", record: judgeProcessRecord{Ended: true, Scrapes: drained}, wantCount: 30, byScrape: true},
		{name: "a log with no final, scraped after the drain", record: judgeProcessRecord{Ended: true, Scrapes: drained}, log: unstampedLog, wantCount: 30, byScrape: true},
		{name: "a process still up whose log has no final, scraped after the drain", record: judgeProcessRecord{Scrapes: drained}, log: unstampedLog, wantCount: 30, byScrape: true},
		{name: "a process still up whose log has no final, last scraped in the drain", record: judgeProcessRecord{Scrapes: before}, log: unstampedLog, wantCount: 30, unmeasured: true},
		{name: "incomplete final, scraped after the drain", record: judgeProcessRecord{Ended: true, Scrapes: drained}, log: incompleteLog, wantCount: 30, byScrape: true},
		{name: "missing final, last scraped in the drain", record: judgeProcessRecord{Ended: true, Scrapes: before}, wantCount: 30, unmeasured: true},
		{name: "lost scrape", record: judgeProcessRecord{Scrapes: []processScrape{scrape(0, 10), scrape(3, 40)}}, wantCount: 30, unmeasured: true},
		{name: "late first scrape", record: judgeProcessRecord{StartTime: winStart.Add(judgeScrapeInterval), Scrapes: []processScrape{scrape(4, 40)}}, wantCount: 40, unmeasured: true},
		{name: "counter reset", record: judgeProcessRecord{Scrapes: []processScrape{scrape(0, 10), scrape(1, 20), scrape(2, 5), scrape(3, 8)}}, log: unstampedLog, wantCount: 10, unmeasured: true},
		{name: "measured record", record: judgeProcessRecord{Scrapes: []processScrape{scrape(0, 10), scrape(1, 40)}}, wantCount: 30},
		{name: "measured log", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(0, 10), scrape(1, 20)}}, log: completeLog, wantCount: 30},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, withOther := range []bool{false, true} {
				name := "alone"
				if withOther {
					name = "with measured process"
				}
				t.Run(name, func(t *testing.T) {
					dir := t.TempDir()
					r := c.record
					r.Address, r.Unstamped = "10.0.0.1:8080", 7
					if c.log != "" {
						r.FinalLog, r.Unstamped = "process.log", 99
						if err := os.WriteFile(filepath.Join(dir, r.FinalLog), []byte(c.log), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					records := []judgeProcessRecord{r}
					wantUnstamped, wantCount := int64(7), c.wantCount
					if withOther {
						records = append(records, judgeProcessRecord{Address: "10.0.0.2:8080", Unstamped: 3,
							Scrapes: []processScrape{scrape(0, 3), scrape(1, 8)}})
						wantUnstamped, wantCount = 10, wantCount+5
					}
					var encoded strings.Builder
					enc := json.NewEncoder(&encoded)
					for _, record := range records {
						if err := enc.Encode(record); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), []byte(encoded.String()), 0o600); err != nil {
						t.Fatal(err)
					}
					procs, err := readEnvoyProcesses(dir)
					if err != nil {
						t.Fatal(err)
					}
					window := sampleWindow(winStart, winEnd, procs, judgeScrapeInterval)
					if window.Unstamped != wantUnstamped {
						t.Errorf("the window counts %d unstamped deliveries, want %d", window.Unstamped, wantUnstamped)
					}
					if window.Unmeasured != c.unmeasured {
						t.Errorf("window unmeasured = %t (%s), want %t", window.Unmeasured, window.Reason, c.unmeasured)
					}
					if h := aggregateHistogram(window.Delta, liveDeliveryMetric, keepDeliveryPath(events.DeliveredSocket)); h.Count != wantCount {
						t.Errorf("the histogram counts %g deliveries, want %g", h.Count, wantCount)
					}
					measures := runJudgeMeasures(judgeInput{Window: window})
					if m := measureByID(t, measures, measureLiveUnstamped); m.Value == nil || *m.Value != float64(wantUnstamped) || m.State != measurePass || m.Gated {
						t.Errorf("live.unstamped is %+v, want an ungated count of %d", m, wantUnstamped)
					}
					named := slices.ContainsFunc(measures, func(m measure) bool {
						return m.ID == measureLastScrapeAfterWindow+".10.0.0.1:8080" && *m.Value == finalScrapeDrain.Seconds() && strings.Contains(m.Reason, "10.0.0.1:8080")
					})
					if named != c.byScrape {
						t.Errorf("the report names the process that its last scrape stands for: %t, want %t (%+v)", named, c.byScrape, window.ByScrape)
					}
					if c.unmeasured {
						if m := measureByID(t, measures, liveP99ID(events.DeliveredSocket)); m.State != measureUnmeasured || m.Value != nil {
							t.Errorf("the unusable histogram gives %+v, want an unmeasured percentile", m)
						}
					}
				})
			}
		})
	}
}
