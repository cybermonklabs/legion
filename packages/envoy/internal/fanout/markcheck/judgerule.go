package markcheck

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
)

// Sample is one sample of a series a case scraped from the rig: the series as the exposition text
// spells it, `name` or `name{label="value",...}`, which is also how a promtool rule test names an
// input series, when it was scraped and its value.
type Sample struct {
	Series string
	At     time.Time
	Value  float64
}

// The promtool release that alerts/test-rules.sh pins, and its archive's SHA-256.
const (
	promtoolVersion = "3.16.0"
	promtoolSHA256  = "68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34"
	promtoolMember  = "prometheus-" + promtoolVersion + ".linux-amd64/promtool"
)

// judgeStep is the step of a judge's input series and of promtool's rule evaluation: each sample
// goes to the step nearest its scrape, and the rule's for is judged to the step.
const judgeStep = time.Second

// JudgeStackName is the one name JudgeStack gives the project, the cluster, the namespace and
// catch-up's deployment.
const JudgeStackName = "markcheck"

// JudgeStack is the stack JudgeRule renders a rule for, and every judge of the rules over the
// rig's series renders for: the rules select a deployment's series by the project_id, cluster and
// namespace labels its scraper adds, which a scrape of the rig lacks, so each input series carries
// this stack's labels, as the deployment's scraper adds them.
var JudgeStack = alertrules.Stack{ProjectID: JudgeStackName, Cluster: JudgeStackName, Namespace: JudgeStackName, CatchupDeployment: JudgeStackName}

// JudgeRule reports whether rule, rendered through alertrules for JudgeStack with its for set to
// hold, fires at the last of samples, the series a case scraped from the rig through its run: it
// writes the rendered rule and a promtool rule test whose input series are the samples, each with
// JudgeStack's labels, at the step nearest its scrape and absent at each step no scrape reached, and
// runs the pinned promtool on two tests at that time, one that expects no alert and one that expects
// the rule's alert alone. It answers false where the first passes, true where the second passes,
// and an error where neither does or promtool cannot run. Promtool's path is PROMTOOL_RUNFILE's, as
// alerts/test-rules.sh reads it: a path relative to TEST_SRCDIR, as Bazel gives a runfile, or an
// absolute path as it is; where PROMTOOL_RUNFILE is unset, the pinned archive is fetched once for
// the process, its SHA-256 checked, and promtool kept in a temporary directory of its own.
func JudgeRule(rule alertrules.Rule, hold time.Duration, samples []Sample) (bool, error) {
	if len(samples) == 0 {
		return false, errors.New("markcheck: no sample to judge the rule over")
	}
	group, err := alertrules.File{Rules: []alertrules.Rule{rule}}.RenderForStack(alertrules.Values{rule.Name: {alertrules.For: hold.Seconds()}}, JudgeStack)
	if err != nil {
		return false, fmt.Errorf("markcheck: render %s at for %s: %w", rule.Name, hold, err)
	}
	rendered, err := group.Marshal()
	if err != nil {
		return false, fmt.Errorf("markcheck: write the render of %s: %w", rule.Name, err)
	}
	promtool, err := promtoolPath()
	if err != nil {
		return false, err
	}
	dir, err := os.MkdirTemp("", "markcheck-judge-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "rules.yaml"), rendered, 0o600); err != nil {
		return false, err
	}
	series, end := inputSeries(samples)
	quiet, err := runRuleTest(promtool, dir, series, end, rule.Name, nil)
	if err != nil {
		return false, err
	}
	if quiet.passed {
		return false, nil
	}
	fired, err := runRuleTest(promtool, dir, series, end, rule.Name, group.Rules[0].Annotations)
	if err != nil {
		return false, err
	}
	if fired.passed {
		return true, nil
	}
	return false, fmt.Errorf("markcheck: promtool passed neither the test that %s is quiet at %s nor the test that it fires then:\n%s\n%s", rule.Name, end, quiet.output, fired.output)
}

// inputSeries are samples as promtool's input series, by series with JudgeStack's labels: each
// sample's value at the step nearest its scrape counted from the first sample's, the later of two at
// one step, and _ at each step no sample reached; and the step of the last sample.
func inputSeries(samples []Sample) (map[string]string, time.Duration) {
	start := samples[0].At
	for _, s := range samples {
		if s.At.Before(start) {
			start = s.At
		}
	}
	steps := map[string]map[int64]float64{}
	var last int64
	for _, s := range samples {
		step := int64(s.At.Sub(start).Round(judgeStep) / judgeStep)
		if steps[s.Series] == nil {
			steps[s.Series] = map[int64]float64{}
		}
		steps[s.Series][step] = s.Value
		last = max(last, step)
	}
	out := map[string]string{}
	for name, values := range steps {
		fields := make([]string, last+1)
		for i := range fields {
			fields[i] = "_"
			if v, ok := values[int64(i)]; ok {
				fields[i] = strconv.FormatFloat(v, 'g', -1, 64)
			}
		}
		out[stackLabelled(name)] = strings.Join(fields, " ")
	}
	return out, time.Duration(last) * judgeStep
}

// stackLabelled is series, `name` or `name{label="value",...}`, with JudgeStack's project_id,
// cluster and namespace labels.
func stackLabelled(series string) string {
	labels := fmt.Sprintf(`project_id=%q,cluster=%q,namespace=%q`, JudgeStack.ProjectID, JudgeStack.Cluster, JudgeStack.Namespace)
	name, rest, braced := strings.Cut(series, "{")
	if !braced || rest == "}" {
		return name + "{" + labels + "}"
	}
	return name + "{" + labels + "," + rest
}

type ruleTestRun struct {
	passed bool
	output string
}

type (
	ruleTestFile struct {
		RuleFiles          []string   `yaml:"rule_files"`
		EvaluationInterval string     `yaml:"evaluation_interval"`
		Tests              []ruleTest `yaml:"tests"`
	}
	ruleTest struct {
		Interval      string          `yaml:"interval"`
		InputSeries   []inputSerie    `yaml:"input_series"`
		AlertRuleTest []alertRuleTest `yaml:"alert_rule_test"`
	}
	inputSerie struct {
		Series string `yaml:"series"`
		Values string `yaml:"values"`
	}
	alertRuleTest struct {
		EvalTime  string     `yaml:"eval_time"`
		Alertname string     `yaml:"alertname"`
		ExpAlerts []expAlert `yaml:"exp_alerts"`
	}
	expAlert struct {
		ExpAnnotations map[string]string `yaml:"exp_annotations"`
	}
)

// runRuleTest runs promtool on one rule test of rules.yaml in dir over series at end: it expects
// alert to fire there with annotations where they are given, and no alert where they are nil.
func runRuleTest(promtool, dir string, series map[string]string, end time.Duration, alert string, annotations map[string]string) (ruleTestRun, error) {
	expected := []expAlert{}
	if annotations != nil {
		expected = []expAlert{{ExpAnnotations: annotations}}
	}
	test := ruleTest{Interval: judgeStep.String(), AlertRuleTest: []alertRuleTest{{EvalTime: end.String(), Alertname: alert, ExpAlerts: expected}}}
	for _, name := range slices.Sorted(maps.Keys(series)) {
		test.InputSeries = append(test.InputSeries, inputSerie{Series: name, Values: series[name]})
	}
	data, err := yaml.Marshal(ruleTestFile{RuleFiles: []string{"rules.yaml"}, EvaluationInterval: judgeStep.String(), Tests: []ruleTest{test}})
	if err != nil {
		return ruleTestRun{}, fmt.Errorf("markcheck: write the rule test of %s: %w", alert, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test.yaml"), data, 0o600); err != nil {
		return ruleTestRun{}, err
	}
	cmd := exec.Command(promtool, "test", "rules", "test.yaml")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return ruleTestRun{passed: true, output: string(out)}, nil
	case errors.As(err, &exit):
		return ruleTestRun{output: string(out)}, nil
	}
	return ruleTestRun{}, fmt.Errorf("markcheck: run %s: %w", promtool, err)
}

var fetched struct {
	once sync.Once
	path string
	err  error
}

// promtoolPath is the promtool JudgeRule runs: PROMTOOL_RUNFILE's, or the pinned archive's, fetched
// once for the process, where PROMTOOL_RUNFILE is unset; either must answer the pinned version.
func promtoolPath() (string, error) {
	path := os.Getenv("PROMTOOL_RUNFILE")
	switch {
	case path == "":
		fetched.once.Do(func() { fetched.path, fetched.err = fetchPromtool() })
		if fetched.err != nil {
			return "", fetched.err
		}
		path = fetched.path
	case !filepath.IsAbs(path):
		root := os.Getenv("TEST_SRCDIR")
		if root == "" {
			return "", errors.New("markcheck: PROMTOOL_RUNFILE names a runfile, and TEST_SRCDIR, the runfiles' root, is unset")
		}
		path = filepath.Join(root, path)
	}
	answered, err := exec.Command(path, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("markcheck: %s --version: %w", path, err)
	}
	if !bytes.HasPrefix(answered, []byte("promtool, version "+promtoolVersion+" ")) {
		first, _, _ := bytes.Cut(answered, []byte("\n"))
		return "", fmt.Errorf("markcheck: %s answers %q, not promtool %s", path, first, promtoolVersion)
	}
	return path, nil
}

// fetchPromtool fetches the pinned promtool archive, refuses it unless its SHA-256 is the pinned
// one, and keeps promtool alone, in a temporary directory of its own.
func fetchPromtool() (string, error) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return "", fmt.Errorf("markcheck: the pinned promtool archive is built for linux/amd64, and this machine is %s/%s: set PROMTOOL_RUNFILE to promtool %s", runtime.GOOS, runtime.GOARCH, promtoolVersion)
	}
	url := "https://github.com/prometheus/prometheus/releases/download/v" + promtoolVersion + "/prometheus-" + promtoolVersion + ".linux-amd64.tar.gz"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("markcheck: fetch %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("markcheck: fetch %s: %s", url, resp.Status)
	}
	archive, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("markcheck: fetch %s: %w", url, err)
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != promtoolSHA256 {
		return "", fmt.Errorf("markcheck: %s is not the archive whose SHA-256 is pinned; refusing it", url)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("markcheck: %s holds no %s", url, promtoolMember)
		}
		if err != nil {
			return "", err
		}
		if h.Name != promtoolMember {
			continue
		}
		dir, err := os.MkdirTemp("", "markcheck-promtool-")
		if err != nil {
			return "", err
		}
		path := filepath.Join(dir, "promtool")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o755)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(f, tr); err != nil {
			_ = f.Close()
			return "", err
		}
		return path, f.Close()
	}
}
