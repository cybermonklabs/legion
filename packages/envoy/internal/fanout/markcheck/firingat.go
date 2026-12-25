package markcheck

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
)

// LagRule is the alert marks-v-long-stop judges: a partition's lag or its lag on ends, counted from
// its newest report plus the time since it, past its threshold.
const LagRule = "envoy_marks_fanout_lag"

// lagThreshold is LagRule's threshold parameter.
const lagThreshold = "seconds"

// LagScrapeEvery is how often a case scrapes the series LagRule reads; at most one judge step, so
// each scrape reaches promtool's input at a step of its own.
const LagScrapeEvery = time.Second

// LagRuleMargin is how much before its threshold LagRule may fire over a partition's series: its
// subquery reads each report's time at a one-minute step, and a report reaches the judge one scrape
// after the lag it reports.
const LagRuleMargin = time.Minute + LagScrapeEvery

// LagRuleAt is rule, LagRule as the alert rules file holds it, with its threshold at threshold and
// every other parameter, the look-back and silence ranges among them, as the file holds it.
func LagRuleAt(rule alertrules.Rule, threshold time.Duration) alertrules.Rule {
	params := maps.Clone(rule.Params)
	param := params[lagThreshold]
	param.Value = threshold.Seconds()
	params[lagThreshold] = param
	rule.Params = params
	return rule
}

// FiringAt reports, for each time of at, whether rule, rendered through alertrules for JudgeStack,
// fires then over samples, the series a case scraped from the rig through its whole run, the
// stretches in which the rig exported nothing among them. It writes one promtool rule test whose
// input series are the samples with JudgeStack's labels (inputSeries), each at the step nearest its
// scrape counted from the first sample's and absent at each step no scrape reached, with one alert
// test for each time, at the step nearest it, that expects no alert, and runs the pinned promtool
// once (promtoolPath): a time whose alert test fails with the rule's alert is one at which the rule
// fires. It answers an error where a time falls before the first sample, or promtool fails in any
// other way.
func FiringAt(rule alertrules.Rule, samples []Sample, at []time.Time) ([]bool, error) {
	if len(samples) == 0 {
		return nil, errors.New("markcheck: no sample to judge the rule over")
	}
	group, err := alertrules.File{Rules: []alertrules.Rule{rule}}.RenderForStack(nil, JudgeStack)
	if err != nil {
		return nil, fmt.Errorf("markcheck: render %s: %w", rule.Name, err)
	}
	rendered, err := group.Marshal()
	if err != nil {
		return nil, fmt.Errorf("markcheck: write the render of %s: %w", rule.Name, err)
	}
	start := samples[0].At
	for _, s := range samples {
		if s.At.Before(start) {
			start = s.At
		}
	}
	series, _ := inputSeries(samples)
	test := ruleTest{Interval: judgeStep.String()}
	for _, name := range slices.Sorted(maps.Keys(series)) {
		test.InputSeries = append(test.InputSeries, inputSerie{Series: name, Values: series[name]})
	}
	steps := make([]time.Duration, len(at))
	for i, when := range at {
		if when.Before(start) {
			return nil, fmt.Errorf("markcheck: %s is before the first sample, at %s", when, start)
		}
		steps[i] = when.Sub(start).Round(judgeStep)
		test.AlertRuleTest = append(test.AlertRuleTest, alertRuleTest{EvalTime: steps[i].String(), Alertname: rule.Name, ExpAlerts: []expAlert{}})
	}
	data, err := yaml.Marshal(ruleTestFile{RuleFiles: []string{"rules.yaml"}, EvaluationInterval: judgeStep.String(), Tests: []ruleTest{test}})
	if err != nil {
		return nil, fmt.Errorf("markcheck: write the rule test of %s: %w", rule.Name, err)
	}
	promtool, err := promtoolPath()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "markcheck-firing-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "rules.yaml"), rendered, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "test.yaml"), data, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command(promtool, "test", "rules", "test.yaml")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, fmt.Errorf("markcheck: run %s: %w", promtool, err)
	}
	firing, err := firingTimes(string(out), rule.Name)
	if err != nil {
		return nil, err
	}
	if exit != nil && len(firing) == 0 {
		return nil, fmt.Errorf("markcheck: promtool failed the rule test of %s with no alert that fired:\n%s", rule.Name, out)
	}
	answer := make([]bool, len(at))
	for i, step := range steps {
		answer[i] = firing[step]
	}
	return answer, nil
}

// firingTimes are the eval times of promtool's output whose alert test of alert, expecting no
// alert, got one; it refuses output that names a failure of any other kind.
func firingTimes(out, alert string) (map[time.Duration]bool, error) {
	firing := map[time.Duration]bool{}
	const head = "alertname: "
	blocks := strings.Split(out, head)
	for _, block := range blocks[1:] {
		line, rest, _ := strings.Cut(block, "\n")
		name, when, ok := strings.Cut(strings.TrimSpace(line), ", time: ")
		when = strings.TrimSuffix(strings.TrimSpace(when), ",")
		got, ok2 := strings.CutPrefix(strings.TrimSpace(rest), "exp:[],")
		if !ok || !ok2 || name != alert {
			return nil, fmt.Errorf("markcheck: promtool reported a failure FiringAt does not read:\n%s", out)
		}
		got = strings.TrimSpace(got)
		if !strings.HasPrefix(got, "got:[") || strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(got, "got:[")), "]") {
			return nil, fmt.Errorf("markcheck: promtool reported a failure at %s with no alert that fired:\n%s", when, out)
		}
		step, err := time.ParseDuration(when)
		if err != nil {
			return nil, fmt.Errorf("markcheck: promtool's eval time %q: %w", when, err)
		}
		firing[step] = true
	}
	return firing, nil
}
