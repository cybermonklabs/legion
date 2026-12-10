package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// harnessCheckout is the checkout this package is in, which the evaluator reads as the harness's
// own: its alert rules and its .github/ci-tools.yaml.
func harnessCheckout(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// noProcessStart is the process starter of an evaluator a test does not start.
func noProcessStart(t *testing.T) ProcessStarter {
	return func(context.Context, string, string, *exec.Cmd) (*ProcessSpool, error) {
		t.Error("the evaluator started a process")
		return nil, errors.New("no process may start in this test")
	}
}

// testEvaluator is an evaluator of this checkout's rules over targets, writing under a directory
// of the test's own.
func testEvaluator(t *testing.T, cfg EvaluatorConfig) *Evaluator {
	t.Helper()
	cfg.Checkout, cfg.WorkDir, cfg.Start = harnessCheckout(t), t.TempDir(), noProcessStart(t)
	cfg.Prometheus.Pin.Version = "3.16.0"
	e, err := NewEvaluator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestTheEvaluatorScrapesAtTheProductionIntervals reads the Prometheus configuration the evaluator
// writes: the rules evaluated every 30 s from the rendered file, each listener generation and
// Dispatch scraped every 60 s and the probe every 10 s, each in a job of its own; and the record
// holds the same intervals, with the alerts read every 5 s.
func TestTheEvaluatorScrapesAtTheProductionIntervals(t *testing.T) {
	t.Parallel()
	type job struct {
		JobName        string `yaml:"job_name"`
		ScrapeInterval string `yaml:"scrape_interval"`
		MetricsPath    string `yaml:"metrics_path"`
		StaticConfigs  []struct {
			Targets []string `yaml:"targets"`
		} `yaml:"static_configs"`
	}
	readConfig := func(t *testing.T, e *Evaluator) (string, []string, []job) {
		t.Helper()
		var config struct {
			Global struct {
				EvaluationInterval string `yaml:"evaluation_interval"`
			} `yaml:"global"`
			RuleFiles     []string `yaml:"rule_files"`
			ScrapeConfigs []job    `yaml:"scrape_configs"`
		}
		data, err := os.ReadFile(e.configPath)
		if err != nil {
			t.Fatal(err)
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(&config); err != nil {
			t.Fatalf("%s:\n%s\n%v", e.configPath, data, err)
		}
		return config.Global.EvaluationInterval, config.RuleFiles, config.ScrapeConfigs
	}
	jobOf := func(name, interval, address string) job {
		j := job{JobName: name, ScrapeInterval: interval, MetricsPath: "/metrics"}
		j.StaticConfigs = append(j.StaticConfigs, struct {
			Targets []string `yaml:"targets"`
		}{Targets: []string{address}})
		return j
	}

	t.Run("a run with a probe", func(t *testing.T) {
		t.Parallel()
		e := testEvaluator(t, EvaluatorConfig{Targets: []ScrapeTarget{
			{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080", Started: true},
			{Program: programListener, InstanceID: "machine-0-b", Address: "127.0.0.1:18082"},
			{Program: programListener, InstanceID: "machine-1-a", Address: "127.0.0.1:18081", Started: true},
			{Program: programDispatch, InstanceID: "dispatch-a", Address: "127.0.0.1:18090", Started: true},
			{Program: scrapeProbe, InstanceID: "probe-a", Address: "127.0.0.1:18095", Started: true},
		}})
		evaluation, ruleFiles, jobs := readConfig(t, e)
		if evaluation != "30s" {
			t.Errorf("global.evaluation_interval is %q; want 30s", evaluation)
		}
		if !slices.Equal(ruleFiles, []string{e.rulesPath}) {
			t.Errorf("rule_files is %v; want the rendered file %s alone", ruleFiles, e.rulesPath)
		}
		want := []job{
			jobOf("listener-machine-0-a", "60s", "127.0.0.1:18080"),
			jobOf("listener-machine-0-b", "60s", "127.0.0.1:18082"),
			jobOf("listener-machine-1-a", "60s", "127.0.0.1:18081"),
			jobOf("dispatch-dispatch-a", "60s", "127.0.0.1:18090"),
			jobOf("probe-probe-a", "10s", "127.0.0.1:18095"),
		}
		gotJSON, wantJSON := runTestJSON(t, jobs), runTestJSON(t, want)
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Errorf("scrape_configs reads\n%s\nwant\n%s", gotJSON, wantJSON)
		}
		wantIntervals := EvaluatorIntervals{ProbeScrapeS: 10, ListenerScrapeS: 60, DispatchScrapeS: 60, EvaluationS: 30, AlertReadS: 5}
		if got := e.Record().Intervals; got != wantIntervals {
			t.Errorf("the record's intervals are %+v; want %+v", got, wantIntervals)
		}
	})

	t.Run("a run without a probe scrapes nothing every 10 s", func(t *testing.T) {
		t.Parallel()
		e := testEvaluator(t, EvaluatorConfig{Targets: []ScrapeTarget{
			{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080", Started: true},
			{Program: programDispatch, InstanceID: "dispatch-a", Address: "127.0.0.1:18090", Started: true},
		}})
		_, _, jobs := readConfig(t, e)
		want := []job{jobOf("listener-machine-0-a", "60s", "127.0.0.1:18080"), jobOf("dispatch-dispatch-a", "60s", "127.0.0.1:18090")}
		if gotJSON, wantJSON := runTestJSON(t, jobs), runTestJSON(t, want); !bytes.Equal(gotJSON, wantJSON) {
			t.Errorf("scrape_configs reads\n%s\nwant\n%s", gotJSON, wantJSON)
		}
	})

	t.Run("an unknown program or a target named twice is refused", func(t *testing.T) {
		t.Parallel()
		for _, targets := range [][]ScrapeTarget{
			{{Program: "nats", InstanceID: "nats-0", Address: "127.0.0.1:8222"}},
			{{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080"}, {Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18081"}},
			{{Program: programListener, InstanceID: "machine-0-a", Address: "18080"}},
		} {
			if _, err := NewEvaluator(EvaluatorConfig{Checkout: harnessCheckout(t), WorkDir: t.TempDir(), Targets: targets}); err == nil {
				t.Errorf("the targets %+v were accepted", targets)
			}
		}
	})
}

// TestTheEvaluatorRendersTheRulesAtTheHarnessCommit renders this checkout's
// packages/envoy/alerts/delivery.rules.yaml through alertrules for a run that starts the listener
// and the probe, so that it evaluates every rule: with no override the render is the committed
// production render byte for byte, and an override of one alert changes that alert's line alone
// and is listed in the record.
func TestTheEvaluatorRendersTheRulesAtTheHarnessCommit(t *testing.T) {
	t.Parallel()
	committed, err := os.ReadFile(filepath.Join(harnessCheckout(t), filepath.FromSlash(rulesCommittedPath)))
	if err != nil {
		t.Fatal(err)
	}
	targets := []ScrapeTarget{
		{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080", Started: true},
		{Program: scrapeProbe, InstanceID: "probe-a", Address: "127.0.0.1:18095", Started: true},
	}

	t.Run("with no override the render is the committed one", func(t *testing.T) {
		t.Parallel()
		e := testEvaluator(t, EvaluatorConfig{Targets: targets})
		rendered, err := os.ReadFile(e.rulesPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(rendered, committed) {
			t.Fatalf("the render of %s is\n%s\nwant the committed %s\n%s", rulesSourcePath, rendered, rulesCommittedPath, committed)
		}
		if dir := filepath.Dir(e.rulesPath); dir != filepath.Join(e.cfg.WorkDir, "evaluator") {
			t.Errorf("the render is written in %s; want the run's work directory's evaluator/", dir)
		}
		rec := e.Record()
		if rec.RulesSource != rulesSourcePath || rec.RulesRendered != e.rulesPath || rec.RulesCommitted != rulesCommittedPath {
			t.Errorf("the record names the rules source %q, render %q and committed render %q", rec.RulesSource, rec.RulesRendered, rec.RulesCommitted)
		}
		if rec.RuleOverrides == nil || len(rec.RuleOverrides) != 0 {
			t.Errorf("the record's rule_overrides are %#v; want an empty list", rec.RuleOverrides)
		}
		if got, want := *e.HarnessRules(), (HarnessRules{Source: rulesSourcePath, Rendered: e.rulesPath, RenderedSHA256: sha256Hex(committed)}); got != want {
			t.Errorf("the build identity records the rules %+v; want %+v", got, want)
		}
		var alerts []string
		for _, r := range rec.Rules {
			if r.Group != "envoy_delivery" {
				t.Errorf("rule %s is in group %q; want envoy_delivery", r.Alert, r.Group)
			}
			alerts = append(alerts, r.Alert)
		}
		want := []string{"envoy_registration_refused", "envoy_session_without_consumer", "envoy_session_consumer_restart", "envoy_probe_delivery_overdue", "envoy_probe_stopped"}
		if !slices.Equal(alerts, want) {
			t.Errorf("the record's rules are %v; want %v", alerts, want)
		}
	})

	t.Run("an override changes its rule alone and is listed", func(t *testing.T) {
		t.Parallel()
		production := testEvaluator(t, EvaluatorConfig{Targets: targets}).Record().Rules[0]
		// An expression that always holds, as a control that makes the alert fire would write.
		override := RuleOverride{Alert: production.Alert, Expr: "vector(1)"}
		e := testEvaluator(t, EvaluatorConfig{Targets: targets, Overrides: []RuleOverride{override}})
		rendered, err := os.ReadFile(e.rulesPath)
		if err != nil {
			t.Fatal(err)
		}
		got, want := strings.Split(string(rendered), "\n"), strings.Split(string(committed), "\n")
		if len(got) != len(want) {
			t.Fatalf("the overridden render has %d lines; the committed one %d:\n%s", len(got), len(want), rendered)
		}
		var changed []int
		for i := range got {
			if got[i] != want[i] {
				changed = append(changed, i)
			}
		}
		if len(changed) != 1 || strings.TrimSpace(got[changed[0]]) != "expr: "+override.Expr || strings.TrimSpace(want[changed[0]]) != "expr: "+production.Expr {
			t.Errorf("the override changed the lines %v of\n%s\nwant the expr line of %s alone", changed, rendered, override.Alert)
		}
		rec := e.Record()
		if wantUsed := []RuleOverrideUsed{{Alert: override.Alert, Expr: override.Expr}}; !slices.Equal(rec.RuleOverrides, wantUsed) {
			t.Errorf("the record's rule_overrides are %+v; want %+v", rec.RuleOverrides, wantUsed)
		}
		if rec.Rules[0].Expr != override.Expr {
			t.Errorf("the record's rule %s reads %q; want the override's %q", rec.Rules[0].Alert, rec.Rules[0].Expr, override.Expr)
		}
		if e.HarnessRules().RenderedSHA256 == sha256Hex(committed) {
			t.Error("the overridden render has the production render's digest")
		}
	})

	t.Run("an override of an alert the file does not have is refused", func(t *testing.T) {
		t.Parallel()
		_, err := NewEvaluator(EvaluatorConfig{Checkout: harnessCheckout(t), WorkDir: t.TempDir(), Targets: targets, Overrides: []RuleOverride{{Alert: "envoy_no_such_alert", For: "1m"}}})
		if err == nil || !strings.Contains(err.Error(), "envoy_no_such_alert") {
			t.Errorf("an override of an unknown alert answered %v; want a refusal naming it", err)
		}
	})
}

// TestTheEvaluatorReadsAlertStatesAndScrapeTimesFromTheCapturedAnswers serves t-spike's Prometheus
// answers (testdata/captured/prometheus/) as the evaluator's Prometheus. It serves them first as
// Prometheus answers before its first evaluation, a copy of the captured answers changed to that
// state: each rule unknown, with the zero lastEvaluation, unknown health and no alert. That read
// fails nothing and records each rule's unknown state with its read time and no evaluation. Then
// the unmodified answers: alerts.json gives the two active instances, pending and firing, and
// nothing for the inactive rule; rules.json the inactive, pending and firing states at each
// rule's evaluation, each after its unknown state; targets.json the target's last scrape. A read
// of the same answers again adds nothing, a later evaluation in which the pending rule fires adds
// that transition, and a failed read is counted. A rules answer with a state none of Prometheus's
// four, or an inactive rule with no lastEvaluation, fails its read and records nothing of the rules.
func TestTheEvaluatorReadsAlertStatesAndScrapeTimesFromTheCapturedAnswers(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	capturedAlerts, capturedRules := capturedBytes(t, "prometheus/alerts.json"), capturedBytes(t, "prometheus/rules.json")
	// notEvaluated is Prometheus's lastEvaluation of a rule it has not evaluated: time.Time{} as JSON.
	const notEvaluated = "0001-01-01T00:00:00Z"
	// eachRule is a rules answer in which edit changed each rule.
	eachRule := func(answer []byte, edit func(rule map[string]any)) []byte {
		t.Helper()
		return editedAnswer(t, answer, func(data map[string]any) {
			for _, r := range data["groups"].([]any)[0].(map[string]any)["rules"].([]any) {
				edit(r.(map[string]any))
			}
		})
	}
	answers := map[string][]byte{
		evaluatorAlertsPath: editedAnswer(t, capturedAlerts, func(data map[string]any) { data["alerts"] = []any{} }),
		evaluatorRulesPath: eachRule(capturedRules, func(rule map[string]any) {
			rule["state"], rule["health"], rule["alerts"] = ruleUnknown, "unknown", []any{}
			rule["lastEvaluation"], rule["evaluationTime"] = notEvaluated, 0
		}),
		evaluatorTargetsPath: capturedBytes(t, "prometheus/targets.json"),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, ok := answers[r.URL.Path]
		mu.Unlock()
		switch {
		case r.Method != http.MethodGet:
			t.Errorf("%s %s: the evaluator only reads", r.Method, r.URL)
			http.Error(w, "read only", http.StatusMethodNotAllowed)
		case !ok:
			t.Errorf("GET %s: no such answer", r.URL)
			http.NotFound(w, r)
		case body == nil:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		}
	}))
	t.Cleanup(server.Close)
	e := testEvaluator(t, EvaluatorConfig{
		Targets: []ScrapeTarget{{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080", Started: true}},
		Address: strings.TrimPrefix(server.URL, "http://"),
		HTTP:    server.Client(),
	})
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	transitionsOf := func(name string) []RuleTransition {
		t.Helper()
		e.mu.Lock()
		defer e.mu.Unlock()
		o := e.observed[ruleKey{"spike", name}]
		if o == nil {
			t.Fatalf("the reads recorded no rule spike/%s", name)
		}
		for _, tr := range o.transitions {
			if tr.ReadAt.IsZero() {
				t.Errorf("spike/%s's transition %+v has no read time", name, tr)
			}
		}
		return slices.Clone(o.transitions)
	}
	type stateAt struct {
		state string
		at    time.Time
	}
	// statesOf is each transition's state and evaluation, the zero time for none.
	statesOf := func(trs []RuleTransition) []stateAt {
		var out []stateAt
		for _, tr := range trs {
			s := stateAt{state: tr.State}
			if tr.At != nil {
				s.at = tr.At.UTC()
			}
			out = append(out, s)
		}
		return out
	}
	unknown := stateAt{state: ruleUnknown}
	activeAt := at("2026-12-09T23:59:27.171820975Z")
	wantRules := map[string][]stateAt{
		"SpikeInactive": {unknown, {ruleInactive, at("2026-12-09T23:59:33.172600528Z")}},
		"SpikePending":  {unknown, {rulePending, at("2026-12-09T23:59:33.172745616Z")}},
		"SpikeFiring":   {unknown, {ruleFiring, at("2026-12-09T23:59:33.172826928Z")}},
	}
	lastScrape := at("2026-12-09T23:59:32.346791325Z")
	check := func(t *testing.T, reads int) EvaluatorRecord {
		t.Helper()
		rec := e.Record()
		if len(rec.Alerts) != 2 {
			t.Fatalf("the record holds the alerts %+v; want the two active instances alone", rec.Alerts)
		}
		for i, want := range []struct{ alert, state string }{{"SpikePending", rulePending}, {"SpikeFiring", ruleFiring}} {
			a := rec.Alerts[i]
			if len(a.Labels) != 1 || a.Labels["alertname"] != want.alert || !a.ActiveAt.Equal(activeAt) || len(a.States) != 1 || a.States[0].State != want.state {
				t.Errorf("alert %d reads %+v; want %s %s since %s", i, a, want.alert, want.state, activeAt)
			}
		}
		for name, want := range wantRules {
			if got := statesOf(transitionsOf(name)); !slices.Equal(got, want) {
				t.Errorf("spike/%s's transitions are %v; want %v", name, got, want)
			}
		}
		if len(rec.Targets) != 1 || rec.Targets[0].ScrapePool != "self" || rec.Targets[0].ScrapeURL != "http://127.0.0.1:19090/metrics" ||
			len(rec.Targets[0].Scrapes) != 1 || !rec.Targets[0].Scrapes[0].At.Equal(lastScrape) || rec.Targets[0].Scrapes[0].Health != "up" {
			t.Errorf("the record's targets are %+v; want the self target scraped at %s, up", rec.Targets, lastScrape)
		}
		if rec.Reads != reads || rec.ReadFailures != 0 || len(rec.ReadErrors) != 0 {
			t.Errorf("the record counts %d reads, %d failed (%v); want %d and none", rec.Reads, rec.ReadFailures, rec.ReadErrors, reads)
		}
		return rec
	}

	// Before Prometheus's first evaluation: each rule unknown, with its read time and no evaluation,
	// and no alert; no read fails.
	if err := e.readOnce(t.Context()); err != nil {
		t.Fatalf("a read of rules Prometheus has not evaluated yet failed: %v", err)
	}
	if rec := e.Record(); len(rec.Alerts) != 0 || rec.Reads != 1 || rec.ReadFailures != 0 {
		t.Errorf("before the first evaluation the record holds the alerts %+v and counts %d reads, %d failed (%v); want no alert and 1 read, none failed", rec.Alerts, rec.Reads, rec.ReadFailures, rec.ReadErrors)
	}
	transition := schemaAt(t, loadResultsSchema(t), "$defs", "evaluator", "properties", "rules", "items", "properties", "transitions", "items")
	states := schemaAt(t, transition, "properties", "state")["enum"].([]any)
	for name := range wantRules {
		trs := transitionsOf(name)
		if got := statesOf(trs); !slices.Equal(got, []stateAt{unknown}) {
			t.Errorf("before the first evaluation spike/%s's transitions are %v; want %s alone, with no evaluation", name, got, ruleUnknown)
			continue
		}
		var recorded map[string]any
		if err := json.Unmarshal(runTestJSON(t, trs[0]), &recorded); err != nil {
			t.Fatal(err)
		}
		for _, key := range transition["required"].([]any) {
			if _, ok := recorded[key.(string)]; !ok {
				t.Errorf("spike/%s's unknown transition %v has no %s, which the schema requires", name, recorded, key)
			}
		}
		if !slices.Contains(states, recorded["state"]) || recorded["at"] != nil || recorded["read_at"] == nil {
			t.Errorf("spike/%s's unknown transition is recorded as %v; want a state of %v, at null and its read_at", name, recorded, states)
		}
	}

	// Prometheus's first evaluation: the captured answers as they are.
	mu.Lock()
	answers[evaluatorAlertsPath], answers[evaluatorRulesPath] = capturedAlerts, capturedRules
	mu.Unlock()
	if err := e.readOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(t, 2)
	// The same answers again: no state of a rule or an alert changed, and no scrape is new.
	if err := e.readOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(t, 3)

	// The next evaluation: the pending rule fires, and the target is scraped again.
	fired, scraped := at("2026-12-09T23:59:34.172745616Z"), at("2026-12-09T23:59:33.346791325Z")
	mu.Lock()
	answers[evaluatorRulesPath] = editedAnswer(t, answers[evaluatorRulesPath], func(data map[string]any) {
		for _, r := range data["groups"].([]any)[0].(map[string]any)["rules"].([]any) {
			if rule := r.(map[string]any); rule["name"] == "SpikePending" {
				rule["state"], rule["lastEvaluation"] = ruleFiring, fired.Format(time.RFC3339Nano)
			}
		}
	})
	answers[evaluatorTargetsPath] = editedAnswer(t, answers[evaluatorTargetsPath], func(data map[string]any) {
		data["activeTargets"].([]any)[0].(map[string]any)["lastScrape"] = scraped.Format(time.RFC3339Nano)
	})
	mu.Unlock()
	if err := e.readOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := statesOf(transitionsOf("SpikePending")), []stateAt{unknown, {rulePending, at("2026-12-09T23:59:33.172745616Z")}, {ruleFiring, fired}}; !slices.Equal(got, want) {
		t.Errorf("spike/SpikePending's transitions are %v; want %v", got, want)
	}
	rec := e.Record()
	if scrapes := rec.Targets[0].Scrapes; len(scrapes) != 2 || !scrapes[1].At.Equal(scraped) {
		t.Errorf("the target's scrapes are %+v; want %s then %s", scrapes, lastScrape, scraped)
	}

	// A read Prometheus does not answer is counted and kept by its error.
	mu.Lock()
	answers[evaluatorAlertsPath] = nil
	mu.Unlock()
	if err := e.readOnce(t.Context()); err == nil || !strings.Contains(err.Error(), evaluatorAlertsPath) {
		t.Fatalf("a read with no alerts answer answered %v; want an error naming %s", err, evaluatorAlertsPath)
	}
	if rec := e.Record(); rec.Reads != 5 || rec.ReadFailures != 1 || len(rec.ReadErrors) != 1 || !strings.Contains(rec.ReadErrors[0].Error, evaluatorAlertsPath) {
		t.Errorf("the record counts %d reads, %d failed (%+v); want 5 and the one", rec.Reads, rec.ReadFailures, rec.ReadErrors)
	}

	// A rule state none of Prometheus's four, and an inactive rule with no lastEvaluation, each fail
	// the read, which records nothing of the rules.
	for i, edit := range []func(rule map[string]any){
		func(rule map[string]any) { rule["state"] = "evaluating" },
		func(rule map[string]any) { rule["lastEvaluation"] = notEvaluated },
	} {
		mu.Lock()
		answers[evaluatorAlertsPath] = capturedAlerts
		answers[evaluatorRulesPath] = eachRule(capturedRules, func(rule map[string]any) {
			if rule["name"] == "SpikeInactive" {
				edit(rule)
			}
		})
		mu.Unlock()
		if err := e.readOnce(t.Context()); err == nil || !strings.Contains(err.Error(), evaluatorRulesPath) {
			t.Errorf("a rules answer with an invalid rule state read as %v; want an error naming %s", err, evaluatorRulesPath)
		}
		if rec := e.Record(); rec.Reads != 6+i || rec.ReadFailures != 2+i {
			t.Errorf("the record counts %d reads, %d failed (%+v); want %d and %d", rec.Reads, rec.ReadFailures, rec.ReadErrors, 6+i, 2+i)
		}
	}
	if got, want := statesOf(transitionsOf("SpikeInactive")), wantRules["SpikeInactive"]; !slices.Equal(got, want) {
		t.Errorf("after the refused reads spike/SpikeInactive's transitions are %v; want %v", got, want)
	}
}

// editedAnswer is a Prometheus answer whose data edit changed.
func editedAnswer(t *testing.T, answer []byte, edit func(data map[string]any)) []byte {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(answer, &decoded); err != nil {
		t.Fatal(err)
	}
	edit(decoded["data"].(map[string]any))
	return runTestJSON(t, decoded)
}

// TestTheEvaluatorReportsARuleOfAnOlderBuildAsNotServed serves raw /metrics answers as the run's
// targets at its start: the 9c715778 listener's (evaluator-baseline-9c715778.metrics) lacks the
// registration and consumer series of the delivery change, so each of the three rules reading
// them is not_served, naming the series it lacks, and no alert of them is recorded; the head
// listener's (evaluator-head.metrics) serves them. The probe's served series are the list its own
// package commits (cmd/envoy-probe/testdata/served-series.txt). A run with no probe reports the
// probe's two rules not_run, for the probe, from its targets before any read, and the rules file
// Prometheus loads holds neither. A listener series the head lacks still makes its rule
// not_served, and a listener that answers /metrics with 404 serves none of its series.
func TestTheEvaluatorReportsARuleOfAnOlderBuildAsNotServed(t *testing.T) {
	t.Parallel()
	probe, err := os.ReadFile(filepath.Join("..", "..", "cmd", "envoy-probe", "testdata", "served-series.txt"))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := capturedBytes(t, "9c715778/dispatch.prom")
	listenerRules := map[string][]string{
		"envoy_registration_refused":     {"envoy_registrations_refused_total"},
		"envoy_session_without_consumer": {"envoy_sessions_without_consumer"},
		"envoy_session_consumer_restart": {"envoy_session_consumer_restarts_total"},
	}
	probeRules := map[string][]string{
		"envoy_probe_delivery_overdue": {"envoy_probe_overdue_messages_total"},
		"envoy_probe_stopped":          {"envoy_probe_last_send_timestamp_seconds"},
	}
	allRules := []string{"envoy_registration_refused", "envoy_session_without_consumer", "envoy_session_consumer_restart", "envoy_probe_delivery_overdue", "envoy_probe_stopped"}
	// started reads the /metrics of a listener (one that answers 404 where listener is nil),
	// Dispatch and, where probe is not nil, the probe, each answered by a server of its own, as
	// Start reads them.
	started := func(t *testing.T, listener, probe []byte) *Evaluator {
		t.Helper()
		listenerAddress := notFoundServer(t)
		if listener != nil {
			listenerAddress = metricsServer(t, listener)
		}
		targets := []ScrapeTarget{
			{Program: programListener, InstanceID: "machine-0-a", Address: listenerAddress, Started: true},
			// A later generation: scraped once it runs, and never read at the start.
			{Program: programListener, InstanceID: "machine-0-b", Address: "127.0.0.1:18082"},
			{Program: programDispatch, InstanceID: "dispatch-a", Address: metricsServer(t, dispatch), Started: true},
		}
		if probe != nil {
			targets = append(targets, ScrapeTarget{Program: scrapeProbe, InstanceID: "probe-a", Address: metricsServer(t, probe), Started: true})
		}
		e := testEvaluator(t, EvaluatorConfig{Targets: targets})
		if err := e.readMetricsAtStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		if reads := e.Record().MetricsAtStart; len(reads) != len(targets)-1 {
			t.Errorf("Start read %d /metrics answers; want one of each started target, %d", len(reads), len(targets)-1)
		}
		return e
	}
	// requireStatuses holds each rule to not_served with the series notServed names for it, to
	// not_run for the program notRun names for it, and to served otherwise.
	requireStatuses := func(t *testing.T, rec EvaluatorRecord, notServed map[string][]string, notRun map[string]string) {
		t.Helper()
		if len(rec.Rules) != len(listenerRules)+len(probeRules) {
			t.Fatalf("the record holds %d rules; want %d", len(rec.Rules), len(listenerRules)+len(probeRules))
		}
		for _, r := range rec.Rules {
			want, isListener := listenerRules[r.Alert]
			if !isListener {
				want = probeRules[r.Alert]
			}
			if !slices.Equal(r.Series, want) {
				t.Errorf("rule %s reads the series %v; want %v", r.Alert, r.Series, want)
			}
			missing, lacks := notServed[r.Alert]
			program, skipped := notRun[r.Alert]
			switch {
			case skipped && (r.Status != ruleNotRun || r.Program != program || r.MissingSeries == nil || len(r.MissingSeries) != 0):
				t.Errorf("rule %s is %s for the program %q, missing %#v; want not_run for %s, missing none", r.Alert, r.Status, r.Program, r.MissingSeries, program)
			case lacks && (r.Status != ruleNotServed || !slices.Equal(r.MissingSeries, missing)):
				t.Errorf("rule %s is %s, missing %v; want not_served, missing %v", r.Alert, r.Status, r.MissingSeries, missing)
			case !lacks && !skipped && (r.Status != ruleServed || r.MissingSeries == nil || len(r.MissingSeries) != 0):
				t.Errorf("rule %s is %s, missing %#v; want served, missing none", r.Alert, r.Status, r.MissingSeries)
			}
			if !skipped && r.Program != "" {
				t.Errorf("rule %s is %s and names the program %q; only a not_run rule names one", r.Alert, r.Status, r.Program)
			}
			if len(r.Transitions) != 0 {
				t.Errorf("rule %s has the transitions %+v; want none, no alert", r.Alert, r.Transitions)
			}
		}
	}

	t.Run("the 9c715778 listener serves none of the delivery change's series", func(t *testing.T) {
		t.Parallel()
		baseline := capturedBytes(t, "evaluator-baseline-9c715778.metrics")
		rec := started(t, baseline, probe).Record()
		requireStatuses(t, rec, listenerRules, nil)
		if m := rec.MetricsAtStart[0]; m.SHA256 != sha256Hex(baseline) || m.InstanceID != "machine-0-a" || m.Status != http.StatusOK || !bytes.Equal(m.Body, baseline) {
			t.Errorf("the record keeps the listener's /metrics as %+v; want status 200, its bytes and their SHA-256", m)
		}
		requireEvaluatorSchema(t, rec)
	})

	t.Run("the head listener serves them", func(t *testing.T) {
		t.Parallel()
		e := started(t, capturedBytes(t, "evaluator-head.metrics"), probe)
		requireStatuses(t, e.Record(), nil, nil)
		requireRendered(t, e, allRules...)
	})

	t.Run("a run with no probe runs none of the probe's rules", func(t *testing.T) {
		t.Parallel()
		notRun := map[string]string{"envoy_probe_delivery_overdue": scrapeProbe, "envoy_probe_stopped": scrapeProbe}
		// The run's programs decide it before any /metrics is read.
		unread := testEvaluator(t, EvaluatorConfig{Targets: []ScrapeTarget{{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080", Started: true}}})
		for _, r := range unread.Record().Rules {
			if want := notRun[r.Alert]; r.Program != want || (want != "") != (r.Status == ruleNotRun) {
				t.Errorf("before any read, rule %s is %q for the program %q; want not_run for the probe's rules alone", r.Alert, r.Status, r.Program)
			}
		}
		e := started(t, capturedBytes(t, "evaluator-head.metrics"), nil)
		rec := e.Record()
		requireStatuses(t, rec, nil, notRun)
		requireRendered(t, e, "envoy_registration_refused", "envoy_session_without_consumer", "envoy_session_consumer_restart")
		requireEvaluatorSchema(t, rec)
	})

	t.Run("a listener series the head lacks makes its rule not_served", func(t *testing.T) {
		t.Parallel()
		head := capturedBytes(t, "evaluator-head.metrics")
		var lacking []byte
		for _, line := range bytes.SplitAfter(head, []byte("\n")) {
			if !bytes.Contains(line, []byte("envoy_sessions_without_consumer")) {
				lacking = append(lacking, line...)
			}
		}
		if bytes.Equal(lacking, head) {
			t.Fatal("evaluator-head.metrics serves no envoy_sessions_without_consumer to take away")
		}
		e := started(t, lacking, probe)
		requireStatuses(t, e.Record(), map[string][]string{"envoy_session_without_consumer": {"envoy_sessions_without_consumer"}}, nil)
		requireRendered(t, e, allRules...)
	})

	t.Run("a listener that answers /metrics with 404 serves none of its series", func(t *testing.T) {
		t.Parallel()
		rec := started(t, nil, probe).Record()
		requireStatuses(t, rec, listenerRules, nil)
		if m := rec.MetricsAtStart[0]; m.InstanceID != "machine-0-a" || m.Status != http.StatusNotFound || m.Body != nil || m.Bytes != 0 || m.SHA256 != "" {
			t.Errorf("the record keeps the listener's 404 as %+v; want status 404 and no body", m)
		}
		requireEvaluatorSchema(t, rec)
		// Any other answer but 200 fails the start.
		failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		t.Cleanup(failing.Close)
		e := testEvaluator(t, EvaluatorConfig{Targets: []ScrapeTarget{{Program: programListener, InstanceID: "machine-0-a", Address: strings.TrimPrefix(failing.URL, "http://"), Started: true}}})
		if err := e.readMetricsAtStart(t.Context()); err == nil || !strings.Contains(err.Error(), "503") {
			t.Errorf("a /metrics answered 503 read as %v; want the start refused, naming the status", err)
		}
	})

	t.Run("a scan of an expression names each series it reads", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			expr string
			want []string
		}{
			{`histogram_quantile(0.99, sum by (le) (rate(envoy_delivery_duration_seconds_bucket{job="listener"}[5m])))`, []string{"envoy_delivery_duration_seconds_bucket"}},
			{`sum(rate(a_sum[1m])) / sum(rate(a_count[1m])) > bool 0.5 and on (instance) b offset 5m`, []string{"a_count", "a_sum", "b"}},
			{`{__name__="by_name", job=~"x|y"} or {"quoted.name"} unless count_values("v", c)`, []string{"by_name", "c", "quoted.name"}},
			{`label_replace(up{a="}{"}, "dst", "$1", 'src', "(.*)") * ignoring (pod) group_left (team) d @ start()`, []string{"d", "up"}},
			{`vector(1) > 1e+00`, nil},
		} {
			got, err := ruleSeries(row.expr)
			if err != nil {
				t.Errorf("%s: %v", row.expr, err)
				continue
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("%s reads %v; want %v", row.expr, got, row.want)
			}
		}
		histogram := []byte("# TYPE envoy_delivery_duration_seconds histogram\n")
		served, err := servedSeriesOf(histogram)
		if err != nil {
			t.Fatal(err)
		}
		if status, missing := ruleStatus([]string{"envoy_delivery_duration_seconds_bucket", "envoy_delivery_duration_seconds_count"}, served); status != ruleServed {
			t.Errorf("a histogram's family serves %v; want its _bucket and _count series", missing)
		}
	})
}

// metricsServer answers body at /metrics and is the address of its listener.
func metricsServer(t *testing.T, body []byte) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/metrics" {
			t.Errorf("%s %s: the evaluator reads /metrics alone", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// notFoundServer answers every request 404, as a build that serves no /metrics does, and is the
// address of its listener.
func notFoundServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// loadedAlerts is each alert of the rules file at path, in order, and the file's bytes.
func loadedAlerts(t *testing.T, path string) ([]string, []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Groups []struct {
			Rules []struct {
				Alert string `yaml:"alert"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var alerts []string
	for _, g := range file.Groups {
		for _, r := range g.Rules {
			alerts = append(alerts, r.Alert)
		}
	}
	return alerts, data
}

// requireRendered holds the rules file Prometheus loads, the one file its configuration names,
// to the alerts want, in order, and the harness's identity to that file's digest.
func requireRendered(t *testing.T, e *Evaluator, want ...string) {
	t.Helper()
	alerts, data := loadedAlerts(t, e.rulesPath)
	if !slices.Equal(alerts, want) {
		t.Errorf("the rules file Prometheus loads holds %v; want %v", alerts, want)
	}
	if got := e.HarnessRules().RenderedSHA256; got != sha256Hex(data) {
		t.Errorf("the harness's identity names the render %s; want the digest of the file Prometheus loads, %s", got, sha256Hex(data))
	}
	config, err := os.ReadFile(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		RuleFiles []string `yaml:"rule_files"`
	}
	if err := yaml.Unmarshal(config, &c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.RuleFiles, []string{e.rulesPath}) {
		t.Errorf("Prometheus loads the rules files %v; want the render %s alone", c.RuleFiles, e.rulesPath)
	}
}

// fakePrometheusVersion is the release of the fake Prometheus an in-process run fetches.
const fakePrometheusVersion = "3.16.0"

// fakeEvaluatorRuntime sets in options the rule evaluator's boundaries for an in-process run,
// which reaches no network: a checkout holding this checkout's alert rules beside a promtool row
// whose digest is a fake release's; the fetch of that release, whose prometheus is a /bin/sh
// loop that exits 0 at SIGTERM; and the address of a Prometheus API that is ready at once and
// answers no alert, rule or target.
func fakeEvaluatorRuntime(t *testing.T, options *WorkloadRuntimeOptions) {
	t.Helper()
	script := []byte("#!/bin/sh\ntrap 'exit 0' TERM\nwhile :; do sleep 0.05; done\n")
	archive := fakeReleaseArchive(t, []archiveMember{{name: "prometheus-" + fakePrometheusVersion + ".linux-amd64/prometheus", data: script}})
	checkout := testCIToolsCheckout(t, fakePrometheusVersion, sha256Hex(archive))
	rules, err := os.ReadFile(filepath.Join(harnessCheckout(t), filepath.FromSlash(rulesSourcePath)))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(checkout, filepath.FromSlash(rulesSourcePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, rules, 0o644); err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{
		evaluatorReadyPath:   "Prometheus Server is Ready.\n",
		evaluatorAlertsPath:  `{"status":"success","data":{"alerts":[]}}`,
		evaluatorRulesPath:   `{"status":"success","data":{"groups":[]}}`,
		evaluatorTargetsPath: `{"status":"success","data":{"activeTargets":[],"droppedTargets":[]}}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if r.Method != http.MethodGet || !ok {
			t.Errorf("%s %s: the fake Prometheus answers the evaluator's reads alone", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)
	var fetched []string
	options.HarnessCheckout = checkout
	options.PrometheusFetch = fakeArchiveFetch(&fetched, archive)
	options.PrometheusAddress = strings.TrimPrefix(server.URL, "http://")
}

// TestTheEvaluatorOfALoadRunLandsInItsRecord runs a load attempt on the in-process stubs, whose
// listeners answer the head listener's /metrics (evaluator-head.metrics), with a fake Prometheus
// (fakeEvaluatorRuntime). The run record's evaluator section holds every rule of the file: the
// listener's served, and the probe's not_run for the probe, which the run does not start. It
// holds each listener's /metrics read at the start, stored as metrics/<instance id>-0.prom, and
// Prometheus's reads. The harness's identity names the rules file Prometheus loaded, which holds
// no probe rule, and the release the checkout's promtool row pins. Prometheus ran as a child of
// the attempt and exited 0 at its stop.
func TestTheEvaluatorOfALoadRunLandsInItsRecord(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	head := capturedBytes(t, "evaluator-head.metrics")
	run.rig.metrics = head
	end := run.run(ctx, t, "load-evaluator")
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
	}
	var rec EvaluatorRecord
	if err := json.Unmarshal(end.Evaluator, &rec); err != nil {
		t.Fatalf("the record's evaluator does not read: %v (%s)", err, end.Evaluator)
	}
	requireEvaluatorSchema(t, rec)
	listenerRules := []string{"envoy_registration_refused", "envoy_session_without_consumer", "envoy_session_consumer_restart"}
	var alerts []string
	for _, r := range rec.Rules {
		alerts = append(alerts, r.Alert)
		want, program := ruleServed, ""
		if !slices.Contains(listenerRules, r.Alert) {
			want, program = ruleNotRun, scrapeProbe
		}
		if r.Status != want || r.Program != program {
			t.Errorf("rule %s is %s for the program %q; want %s for %q", r.Alert, r.Status, r.Program, want, program)
		}
	}
	if want := append(slices.Clone(listenerRules), "envoy_probe_delivery_overdue", "envoy_probe_stopped"); !slices.Equal(alerts, want) {
		t.Errorf("the record's rules are %v; want every rule of the file, %v", alerts, want)
	}
	if len(rec.MetricsAtStart) != 2 {
		t.Fatalf("the record holds the start's /metrics reads %+v; want one of each listener", rec.MetricsAtStart)
	}
	for i, id := range []string{"listener-0", "listener-1"} {
		if m := rec.MetricsAtStart[i]; m.Program != programListener || m.InstanceID != id || m.Status != http.StatusOK || m.SHA256 != sha256Hex(head) || m.Bytes != len(head) {
			t.Errorf("the start's read %d is %+v; want %s's /metrics, status 200, of the head's digest", i, m, id)
		}
		stored, err := run.store.ReadObject(ctx, "metrics/"+id+"-0.prom", "")
		if err != nil || !bytes.Equal(stored, head) {
			t.Errorf("metrics/%s-0.prom holds %d bytes (%v); want the /metrics body read at the start", id, len(stored), err)
		}
	}
	if rec.Reads < 2 || rec.ReadFailures != 0 {
		t.Errorf("the record counts %d reads of Prometheus, %d failed (%+v); want one at the start and one at the stop at least, none failed", rec.Reads, rec.ReadFailures, rec.ReadErrors)
	}
	pin, err := ReadPrometheusPin(run.options.HarnessCheckout)
	if err != nil {
		t.Fatal(err)
	}
	if p := end.Harness.Prometheus; p == nil || *p != (HarnessPrometheus{Version: pin.Version, ArchiveSHA256: pin.Digest}) || rec.PrometheusVersion != pin.Version {
		t.Errorf("the harness's identity names the Prometheus %+v, the evaluator %s; want the promtool row's %s, %s", p, rec.PrometheusVersion, pin.Version, pin.Digest)
	}
	rules := end.Harness.Rules
	if rules == nil || rules.Source != rulesSourcePath || rules.Rendered != rec.RulesRendered {
		t.Fatalf("the harness's identity names the rules %+v; want %s rendered at %s", rules, rulesSourcePath, rec.RulesRendered)
	}
	loaded, data := loadedAlerts(t, rules.Rendered)
	if !slices.Equal(loaded, listenerRules) || rules.RenderedSHA256 != sha256Hex(data) {
		t.Errorf("Prometheus loaded the rules %v of digest %s; want the listener's alone, of the identity's digest %s", loaded, sha256Hex(data), rules.RenderedSHA256)
	}
	i := slices.IndexFunc(end.ProcessOutput, func(o ProcessOutput) bool { return o.InstanceID == evaluatorInstanceID })
	if i < 0 {
		t.Fatalf("the attempt ran no Prometheus child: %+v", end.ProcessOutput)
	}
	if o := end.ProcessOutput[i]; o.Program != evaluatorProgram || len(o.Problems()) != 0 || o.WaitResult == nil || !o.WaitResult.Succeeded() {
		t.Errorf("Prometheus's output is %+v; want it complete, and its exit 0 at the stop", o)
	}
}

// requireEvaluatorSchema holds rec's JSON to the required fields and the status enum of
// results-v1.schema.json's $defs.evaluator.
func requireEvaluatorSchema(t *testing.T, rec EvaluatorRecord) {
	t.Helper()
	schema := loadResultsSchema(t)
	evaluator := schemaAt(t, schema, "$defs", "evaluator")
	var got map[string]any
	if err := json.Unmarshal(runTestJSON(t, rec), &got); err != nil {
		t.Fatal(err)
	}
	requireKeys := func(what string, node map[string]any, value any) {
		t.Helper()
		object, ok := value.(map[string]any)
		if !ok {
			t.Errorf("%s is %T, not an object", what, value)
			return
		}
		required, _ := node["required"].([]any)
		for _, key := range required {
			if _, ok := object[key.(string)]; !ok {
				t.Errorf("%s has no %s, which the schema requires", what, key)
			}
		}
	}
	requireKeys("evaluator", evaluator, got)
	requireKeys("evaluator.intervals", schemaAt(t, evaluator, "properties", "intervals"), got["intervals"])
	ruleNode := schemaAt(t, evaluator, "properties", "rules", "items")
	statuses := schemaAt(t, ruleNode, "properties", "status")["enum"].([]any)
	for i, r := range got["rules"].([]any) {
		requireKeys(fmt.Sprintf("evaluator.rules[%d]", i), ruleNode, r)
		if status := r.(map[string]any)["status"]; !slices.Contains(statuses, status) {
			t.Errorf("rule %d's status %v is none of %v", i, status, statuses)
		}
	}
}
