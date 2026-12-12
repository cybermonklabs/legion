package metrics

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// issueLabels are the labels of a counter of deliveries by route and event, kept whole, and by
// action and result, from fixed lists: the issues event serves its own actions and none, every
// other event none alone, and every event every result.
func issueLabels() WholeLabels {
	return WholeLabels{
		Whole: []string{"route", "event"},
		Fixed: []Label{
			{Name: "action", Values: []string{"opened", "closed", "created", "none"}},
			{Name: "result", Values: []string{"ok", "failed"}},
		},
		Lists: func(whole []string) [][]string {
			if whole[1] == "issues" {
				return [][]string{{"opened", "closed", "none"}, nil}
			}
			return [][]string{{"none"}, nil}
		},
	}
}

// A counter whose leading labels are kept whole serves no series before its first count, since no
// whole value is known before it comes. Each tuple of whole values serves, from its first count,
// its own block: every value of each fixed label that tuple's lists give, Other among them, at 0
// but the cell counted, and none of the values the other tuples serve. A value outside its tuple's
// list counts as that label's Other, a value another tuple serves included, and a whole value a
// call leaves out counts as the empty value. A nil counter counts nothing.
func TestAWholeLabelCounterServesEachTuplesOwnBlockFromItsFirstCount(t *testing.T) {
	t.Parallel()
	r := New()
	deliveries := r.NewWholeCounter("envoy_test_deliveries_total", "Deliveries the test counts", issueLabels())
	const head = "# HELP envoy_test_deliveries_total Deliveries the test counts\n# TYPE envoy_test_deliveries_total counter\n"
	if body := scrape(t, r); body != head {
		t.Fatalf("the scrape before any count reads\n%s\nwant\n%s", body, head)
	}

	deliveries.Inc("github", "issues", "opened", "ok")
	issuesBlock := head
	for _, action := range []string{"closed", "none", "opened", "other"} {
		for _, result := range []string{"failed", "ok", "other"} {
			count := 0
			if action == "opened" && result == "ok" {
				count = 1
			}
			issuesBlock += fmt.Sprintf("envoy_test_deliveries_total{route=\"github\",event=\"issues\",action=%q,result=%q} %d\n", action, result, count)
		}
	}
	if body := scrape(t, r); body != issuesBlock {
		t.Fatalf("the scrape after the first issues delivery reads\n%s\nwant its own block at 0 but the cell counted:\n%s", body, issuesBlock)
	}

	deliveries.Inc("github", "push", "none", "ok")
	deliveries.Inc("github", "push", "created", "failed")
	deliveries.Add(2, "github", "push", "opened", "lost")
	deliveries.Inc("slack")
	deliveries.Add(0, "github", "push", "none", "ok")
	var unset *WholeCounter
	unset.Inc("github", "push", "none", "ok")
	want := issuesBlock +
		`envoy_test_deliveries_total{route="github",event="push",action="none",result="failed"} 0` + "\n" +
		`envoy_test_deliveries_total{route="github",event="push",action="none",result="ok"} 1` + "\n" +
		`envoy_test_deliveries_total{route="github",event="push",action="none",result="other"} 0` + "\n" +
		`envoy_test_deliveries_total{route="github",event="push",action="other",result="failed"} 1` + "\n" +
		`envoy_test_deliveries_total{route="github",event="push",action="other",result="ok"} 0` + "\n" +
		`envoy_test_deliveries_total{route="github",event="push",action="other",result="other"} 2` + "\n" +
		`envoy_test_deliveries_total{route="slack",event="",action="none",result="failed"} 0` + "\n" +
		`envoy_test_deliveries_total{route="slack",event="",action="none",result="ok"} 0` + "\n" +
		`envoy_test_deliveries_total{route="slack",event="",action="none",result="other"} 0` + "\n" +
		`envoy_test_deliveries_total{route="slack",event="",action="other",result="failed"} 0` + "\n" +
		`envoy_test_deliveries_total{route="slack",event="",action="other",result="ok"} 0` + "\n" +
		`envoy_test_deliveries_total{route="slack",event="",action="other",result="other"} 1` + "\n"
	if body := scrape(t, r); body != want {
		t.Fatalf("the scrape reads\n%s\nwant\n%s", body, want)
	}
}

// Registry.Series lists a metric whose leading labels are kept whole as fixed: the whole labels
// with no list, first and in their order, then each fixed label with every value it declares,
// Other added, whether or not a tuple has served it yet. A histogram's maximum gauge carries the
// same labels.
func TestTheSeriesOfAWholeLabelMetricListTheWholeLabelsWithNoList(t *testing.T) {
	t.Parallel()
	r := New()
	r.NewWholeCounter("envoy_test_deliveries_total", "Deliveries the test counts", issueLabels())
	r.NewWholeHistogramWithMax("envoy_test_body_bytes", "Body bytes the test reads", []float64{10}, nil,
		WholeLabels{Whole: []string{"route"}})
	wantDeliveries := []Label{
		{Name: "route"}, {Name: "event"},
		{Name: "action", Values: []string{"opened", "closed", "created", "none", Other}},
		{Name: "result", Values: []string{"ok", "failed", Other}},
	}
	want := []Series{
		{Name: "envoy_test_deliveries_total", Type: "counter", Labels: wantDeliveries, Fixed: true},
		{Name: "envoy_test_body_bytes", Type: "histogram", Labels: []Label{{Name: "route"}}, Fixed: true},
		{Name: "envoy_test_body_bytes_max", Type: "gauge", Labels: []Label{{Name: "route"}}, Fixed: true},
	}
	got := r.Series()
	if !slices.EqualFunc(got, want, func(a, b Series) bool {
		return a.Name == b.Name && a.Type == b.Type && a.Fixed == b.Fixed &&
			slices.EqualFunc(a.Labels, b.Labels, func(x, y Label) bool { return x.Name == y.Name && slices.Equal(x.Values, y.Values) })
	}) {
		t.Fatalf("the registry lists\n%+v\nwant\n%+v", got, want)
	}
}

// A histogram whose leading labels are kept whole serves, from each tuple's first observation, its
// buckets, sum and count and its maximum gauge's series, which holds the largest observation of the
// last two minutes on the histogram's clock; a tuple nothing observed serves nothing.
func TestAWholeLabelHistogramServesItsMaximumForEachTuple(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	r := New()
	bodies := r.NewWholeHistogramWithMax("envoy_test_body_bytes", "Body bytes the test reads", []float64{10, 100}, fake,
		WholeLabels{Whole: []string{"route"}})
	const head = "# HELP envoy_test_body_bytes Body bytes the test reads\n# TYPE envoy_test_body_bytes histogram\n" +
		"# HELP envoy_test_body_bytes_max The largest envoy_test_body_bytes observation in the last 2m0s\n# TYPE envoy_test_body_bytes_max gauge\n"
	if body := scrape(t, r); body != head {
		t.Fatalf("the scrape before any observation reads\n%s\nwant\n%s", body, head)
	}

	bodies.Observe(50, "github")
	fake.Advance(time.Minute)
	bodies.Observe(5, "github")
	var unset *WholeHistogram
	unset.Observe(7, "github")
	want := "# HELP envoy_test_body_bytes Body bytes the test reads\n# TYPE envoy_test_body_bytes histogram\n" +
		`envoy_test_body_bytes_bucket{route="github",le="10"} 1` + "\n" +
		`envoy_test_body_bytes_bucket{route="github",le="100"} 2` + "\n" +
		`envoy_test_body_bytes_bucket{route="github",le="+Inf"} 2` + "\n" +
		`envoy_test_body_bytes_sum{route="github"} 55` + "\n" +
		`envoy_test_body_bytes_count{route="github"} 2` + "\n" +
		"# HELP envoy_test_body_bytes_max The largest envoy_test_body_bytes observation in the last 2m0s\n# TYPE envoy_test_body_bytes_max gauge\n" +
		`envoy_test_body_bytes_max{route="github"} 50` + "\n"
	if body := scrape(t, r); body != want {
		t.Fatalf("the scrape reads\n%s\nwant\n%s", body, want)
	}
	fake.Advance(61 * time.Second)
	if got, ok := sampleOf(scrape(t, r), `envoy_test_body_bytes_max{route="github"}`); !ok || got != "5" {
		t.Fatalf("121 s after the larger observation the maximum reads %q (written: %v); want 5, the smaller one", got, ok)
	}
}

// A metric whose leading labels are kept whole refuses, loudly and naming what is wrong, a label
// both kept whole and fixed at its registration, and a tuple's list that holds a value its label
// does not declare at that tuple's first count: either would write a series its declared labels do
// not name.
func TestAWholeLabelMetricRefusesLabelsItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	refusal := func(do func()) (message string) {
		defer func() { message = fmt.Sprint(recover()) }()
		do()
		return ""
	}
	twice := refusal(func() {
		New().NewWholeCounter("envoy_test_twice_total", "A label named twice", WholeLabels{
			Whole: []string{"route"},
			Fixed: []Label{{Name: "route", Values: []string{"github"}}},
		})
	})
	if !strings.Contains(twice, "envoy_test_twice_total") || !strings.Contains(twice, `"route"`) {
		t.Fatalf("a label both kept whole and fixed is refused with %q; want a panic naming the metric and the label", twice)
	}
	undeclared := New().NewWholeCounter("envoy_test_undeclared_total", "A list past its label", WholeLabels{
		Whole: []string{"event"},
		Fixed: []Label{{Name: "action", Values: []string{"opened"}}},
		Lists: func([]string) [][]string { return [][]string{{"opened", "renamed"}} },
	})
	got := refusal(func() { undeclared.Inc("issues", "opened") })
	for _, part := range []string{"envoy_test_undeclared_total", `"action"`, `"renamed"`} {
		if !strings.Contains(got, part) {
			t.Fatalf("a tuple's list past its label's values is refused with %q; want a panic naming %s", got, part)
		}
	}
}
