package evals

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
)

// pageLines keeps the attributes of each debug line a page logs (logPage).
type pageLines struct {
	mu    sync.Mutex
	lines []map[string]slog.Value
}

func (p *pageLines) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelDebug
}
func (p *pageLines) WithAttrs([]slog.Attr) slog.Handler { return p }
func (p *pageLines) WithGroup(string) slog.Handler      { return p }
func (p *pageLines) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "dispatch: the eval day-row refresher read a page of changes" {
		return nil
	}
	values := map[string]slog.Value{}
	record.Attrs(func(attr slog.Attr) bool {
		values[attr.Key] = attr.Value
		return true
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = append(p.lines, values)
	return nil
}

// TestAPagesLineSplitsItsNamingIntoAttributionAndTheRestOfItsReads (dispatch://INFRA-2918, the
// recompute at ten times the rate): with the debug line on, the page that reads a production job's
// failure states how long its delivery day reads spent attributing their items (attribution_ms),
// the rest of those reads (day_reads_ms), and how many pull requests they attributed
// (attributed_prs): every pull request of the days it read, and some; the two times within the
// span from its read of the changes to its first write of the delivery rows, and every moment the
// line stated before still stated. Not parallel: it sets the process's default logger, which a
// test running beside it would log through.
func TestAPagesLineSplitsItsNamingIntoAttributionAndTheRestOfItsReads(t *testing.T) {
	r := newRefresherRig(t)
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 5})
	r.settle(t)
	r.pass(t)
	at := slices.IndexFunc(deliveries.Runs, func(run delivery.DeliveryRun) bool {
		return run.Kind == delivery.DeliveryRunKindDeploy && slices.ContainsFunc(deliveries.Jobs[run.RunID], func(job delivery.DeliveryRunJob) bool {
			return slices.Contains(deliveries.Settings.ProductionJobNames, job.Name) && job.Conclusion != nil && *job.Conclusion == delivery.DeliveryJobConclusionSuccess
		})
	})
	if at < 0 {
		t.Fatal("the history holds no deploy whose production job succeeded")
	}
	run := deliveries.Runs[at]
	r.exec(t, "fail the deploy's production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = any($3)`,
		run.Repo, run.RunID, deliveries.Settings.ProductionJobNames)
	lines := &pageLines{}
	previous := slog.Default()
	slog.SetDefault(slog.New(lines))
	r.pass(t)
	slog.SetDefault(previous)
	var page map[string]slog.Value
	for _, line := range lines.lines {
		if line["changes"].Int64() > 0 && line["delivery_began_unix_us"].Int64() > 0 {
			page = line
		}
	}
	if page == nil {
		t.Fatalf("no page that read changes wrote the delivery rows; lines: %v", lines.lines)
	}
	for _, key := range []string{"after", "through", "pass_began_unix_us", "read_unix_us", "delivery_folded_unix_us", "delivery_committed_unix_us", "ended_unix_us"} {
		if _, held := page[key]; !held {
			t.Errorf("the page's line states no %s", key)
		}
	}
	attribution, reads, prs := page["attribution_ms"].Float64(), page["day_reads_ms"].Float64(), page["attributed_prs"].Int64()
	naming := float64(page["delivery_began_unix_us"].Int64()-page["read_unix_us"].Int64()) / 1000
	if prs <= 0 || attribution <= 0 || reads <= 0 || attribution+reads > naming {
		t.Errorf("the page attributed %d pull requests in %.3f ms and read the rest of its days in %.3f ms, of a naming of %.3f ms; want both times above 0 and within it",
			prs, attribution, reads, naming)
	}
	t.Logf("the page of %d changes named its days in %.3f ms: %.3f ms attributing %d pull requests, %.3f ms in the rest of its day reads (%s)",
		page["changes"].Int64(), naming, attribution, prs, reads, strings.Join([]string{run.Repo}, ""))
}
