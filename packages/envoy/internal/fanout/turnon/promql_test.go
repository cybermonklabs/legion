package turnon

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
)

var testStack = Stack{ProjectID: "example-project", Cluster: "example-cluster", Namespace: "example-ns"}

func selectorTexts(t *testing.T, query string) []string {
	t.Helper()
	selectors, err := querySelectors(query)
	if err != nil {
		t.Fatalf("querySelectors(%q): %v", query, err)
	}
	var texts []string
	for _, s := range selectors {
		texts = append(texts, s.String())
	}
	return texts
}

// The scanner finds every series selector of a query, past functions, aggregations' label lists,
// vector matching, ranges, subqueries, offsets and strings, and refuses a malformed query.
func TestQuerySelectorsFindsEverySelector(t *testing.T) {
	t.Parallel()
	file, err := alertrules.Parse(alerts.DeliveryRules)
	if err != nil {
		t.Fatal(err)
	}
	group, err := file.RenderForStack(nil, testStack.alertrules("hub-a"))
	if err != nil {
		t.Fatal(err)
	}
	served := append(ReplicaSeries(), PartitionSeries()...)
	rules := 0
	for _, rule := range group.Rules {
		if rule.Annotations["owner"] != "marks" {
			continue
		}
		rules++
		selectors, err := querySelectors(rule.Expr)
		if err != nil {
			t.Fatalf("%s: %v", rule.Alert, err)
		}
		var got, want []string
		for _, s := range selectors {
			if !slices.Contains(got, s.name) {
				got = append(got, s.name)
			}
		}
		for _, name := range served {
			if strings.Contains(rule.Expr, name) {
				want = append(want, name)
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if len(got) == 0 || !slices.Equal(got, want) {
			t.Errorf("%s: the selectors of %q name %v, want %v", rule.Alert, rule.Expr, got, want)
		}
		for _, s := range selectors {
			text := s.withStack(testStack)
			for _, label := range []string{`project_id="example-project"`, `cluster="example-cluster"`, `namespace="example-ns"`} {
				if strings.Count(text, label) != 1 {
					t.Errorf("%s: the stack's selector %s holds %s %d times, want once", rule.Alert, text, label, strings.Count(text, label))
				}
			}
		}
	}
	if rules != 5 {
		t.Errorf("the rules file holds %d rules the owner marks answers, want 5", rules)
	}

	for _, row := range []struct {
		query string
		want  []string
	}{
		{`rate(http_requests_total{job="api",code=~"5.."}[5m] offset 1h)`, []string{`http_requests_total{job="api",code=~"5.."}`}},
		{`sum by (job, instance) (up{job!="x"}) / on (job) group_left (team) team_info`, []string{`up{job!="x"}`, `team_info`}},
		{`max_over_time(timestamp(foo{a="}{,"})[1h:1m])`, []string{`foo{a="}{,"}`}},
		{`{__name__="bar", x='y'}`, []string{`bar{x="y"}`}},
		{`absent_over_time(baz[10m]) and on () count_over_time(baz[20h])`, []string{`baz`, `baz`}},
		{`foo offset -5m > bool 2 unless ignoring (a) bar{b!~"c|d"}`, []string{`foo`, `bar{b!~"c|d"}`}},
		{`topk(3, quux) without (instance)`, []string{`quux`}},
		{`time() - 5 + vector(1)`, nil},
		{`x{project_id="other"}`, []string{`x{project_id="other"}`}},
	} {
		if got := selectorTexts(t, row.query); !reflect.DeepEqual(got, row.want) {
			t.Errorf("querySelectors(%q) = %q, want %q", row.query, got, row.want)
		}
	}
	if got := selectorTexts(t, `x{project_id="other"}`); len(got) == 1 {
		selectors, _ := querySelectors(`x{project_id="other"}`)
		if text := selectors[0].withStack(testStack); text != `x{project_id="other",cluster="example-cluster",namespace="example-ns"}` {
			t.Errorf("a selector with its own project_id gained %s, want its own kept and the other two added", text)
		}
	}
	for _, malformed := range []string{`foo{a="b"`, `sum(foo`, `foo{a=b}`, `foo{a="b}`, `foo[5m`, `foo)`, `{}`} {
		if selectors, err := querySelectors(malformed); err == nil {
			t.Errorf("querySelectors(%q) = %v, want a refusal", malformed, selectors)
		}
	}
}
