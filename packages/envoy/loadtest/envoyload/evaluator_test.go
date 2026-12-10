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
// packages/envoy/alerts/delivery.rules.yaml through alertrules: with no override the render is the
// committed production render byte for byte, and an override of one alert changes that alert's
// line alone and is listed in the record.
func TestTheEvaluatorRendersTheRulesAtTheHarnessCommit(t *testing.T) {
	t.Parallel()
	committed, err := os.ReadFile(filepath.Join(harnessCheckout(t), filepath.FromSlash(rulesCommittedPath)))
	if err != nil {
		t.Fatal(err)
	}
	listener := []ScrapeTarget{{Program: programListener, InstanceID: "machine-0-a", Address: "127.0.0.1:18080", Started: true}}

	t.Run("with no override the render is the committed one", func(t *testing.T) {
		t.Parallel()
		e := testEvaluator(t, EvaluatorConfig{Targets: listener})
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
		production := testEvaluator(t, EvaluatorConfig{Targets: listener}).Record().Rules[0]
		// An expression that always holds, as a control that makes the alert fire would write.
		override := RuleOverride{Alert: production.Alert, Expr: "vector(1)"}
		e := testEvaluator(t, EvaluatorConfig{Targets: listener, Overrides: []RuleOverride{override}})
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
		_, err := NewEvaluator(EvaluatorConfig{Checkout: harnessCheckout(t), WorkDir: t.TempDir(), Targets: listener, Overrides: []RuleOverride{{Alert: "envoy_no_such_alert", For: "1m"}}})
		if err == nil || !strings.Contains(err.Error(), "envoy_no_such_alert") {
			t.Errorf("an override of an unknown alert answered %v; want a refusal naming it", err)
		}
	})
}

// TestTheEvaluatorReadsAlertStatesAndScrapeTimesFromTheCapturedAnswers serves t-spike's unmodified
// Prometheus answers (testdata/captured/prometheus/) as the evaluator's Prometheus: alerts.json
// gives the two active instances, pending and firing, and nothing for the inactive rule;
// rules.json the inactive, pending and firing states at each rule's evaluation; targets.json the
// target's last scrape. A read of the same answers again adds nothing, a later evaluation in which
// the pending rule fires adds that transition, and a failed read is counted.
func TestTheEvaluatorReadsAlertStatesAndScrapeTimesFromTheCapturedAnswers(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	answers := map[string][]byte{
		evaluatorAlertsPath:  capturedBytes(t, "prometheus/alerts.json"),
		evaluatorRulesPath:   capturedBytes(t, "prometheus/rules.json"),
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
	statesOf := func(trs []RuleTransition) []stateAt {
		var out []stateAt
		for _, tr := range trs {
			out = append(out, stateAt{tr.State, tr.At.UTC()})
		}
		return out
	}
	activeAt := at("2026-12-09T23:59:27.171820975Z")
	wantRules := map[string][]stateAt{
		"SpikeInactive": {{ruleInactive, at("2026-12-09T23:59:33.172600528Z")}},
		"SpikePending":  {{rulePending, at("2026-12-09T23:59:33.172745616Z")}},
		"SpikeFiring":   {{ruleFiring, at("2026-12-09T23:59:33.172826928Z")}},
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

	if err := e.readOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(t, 1)
	// The same answers again: no state of a rule or an alert changed, and no scrape is new.
	if err := e.readOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(t, 2)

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
	if got, want := statesOf(transitionsOf("SpikePending")), []stateAt{{rulePending, at("2026-12-09T23:59:33.172745616Z")}, {ruleFiring, fired}}; !slices.Equal(got, want) {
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
	if rec := e.Record(); rec.Reads != 4 || rec.ReadFailures != 1 || len(rec.ReadErrors) != 1 || !strings.Contains(rec.ReadErrors[0].Error, evaluatorAlertsPath) {
		t.Errorf("the record counts %d reads, %d failed (%+v); want 4 and the one", rec.Reads, rec.ReadFailures, rec.ReadErrors)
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
// package commits (cmd/envoy-probe/testdata/served-series.txt), and a run with no probe reports
// the probe's two rules not_served.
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
	// started reads the /metrics of a listener, Dispatch and, where probe is not nil, the probe,
	// each answered by a server of its own, as Start reads them.
	started := func(t *testing.T, listener, probe []byte) *Evaluator {
		t.Helper()
		targets := []ScrapeTarget{
			{Program: programListener, InstanceID: "machine-0-a", Address: metricsServer(t, listener), Started: true},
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
	requireStatuses := func(t *testing.T, rec EvaluatorRecord, notServed map[string][]string) {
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
			switch {
			case lacks && (r.Status != ruleNotServed || !slices.Equal(r.MissingSeries, missing)):
				t.Errorf("rule %s is %s, missing %v; want not_served, missing %v", r.Alert, r.Status, r.MissingSeries, missing)
			case !lacks && (r.Status != ruleServed || r.MissingSeries == nil || len(r.MissingSeries) != 0):
				t.Errorf("rule %s is %s, missing %#v; want served, missing none", r.Alert, r.Status, r.MissingSeries)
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
		requireStatuses(t, rec, listenerRules)
		if rec.MetricsAtStart[0].SHA256 != sha256Hex(baseline) || rec.MetricsAtStart[0].InstanceID != "machine-0-a" || !bytes.Equal(rec.MetricsAtStart[0].Body, baseline) {
			t.Errorf("the record keeps the listener's /metrics as %+v; want its bytes and their SHA-256", rec.MetricsAtStart[0])
		}
		requireEvaluatorSchema(t, rec)
	})

	t.Run("the head listener serves them", func(t *testing.T) {
		t.Parallel()
		requireStatuses(t, started(t, capturedBytes(t, "evaluator-head.metrics"), probe).Record(), nil)
	})

	t.Run("a run with no probe serves none of the probe's series", func(t *testing.T) {
		t.Parallel()
		requireStatuses(t, started(t, capturedBytes(t, "evaluator-head.metrics"), nil).Record(), probeRules)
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
